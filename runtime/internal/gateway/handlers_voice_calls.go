package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type voiceUtterance = seams.VoiceCallUtterance
type voiceCall = seams.VoiceCall
type voiceCallState = seams.VoiceArchive

func (s *PublicServer) handleVoiceCalls(w http.ResponseWriter, r *http.Request) {
	p, _ := principalFromContext(r.Context())
	if r.Method != http.MethodGet {
		if err := s.requireHumanOrigin(p); err != nil {
			mapError(w, r, err)
			return
		}
	}
	thread, err := s.repo.GetThread(r.Context(), r.PathValue("tid"))
	if err != nil {
		mapError(w, r, err)
		return
	}
	if thread.UserID != p.UserID {
		mapError(w, r, seams.ErrNotFound)
		return
	}

	var create struct {
		RequestID string `json:"request_id"`
		voiceCall
		FeedbackComment *string `json:"feedback_comment"`
	}
	var patch struct {
		RequestID       string  `json:"request_id"`
		Feedback        *string `json:"feedback"`
		FeedbackComment *string `json:"feedback_comment,omitempty"`
		Title           *string `json:"title"`
		Summary         *string `json:"summary"`
	}
	var requestID, callID, digest string
	if r.Method != http.MethodGet {
		var body any = &create
		if r.Method == http.MethodPatch {
			body = &patch
		}
		if decodeStrictJSON(r, body, false) != nil {
			writeError(w, r, 400, "INVALID", "invalid call payload")
			return
		}
		requestID, callID = create.RequestID, create.CallID
		if r.Method == http.MethodPatch {
			requestID, callID = patch.RequestID, r.PathValue("cid")
		}
		id, err := uuid.Parse(requestID)
		if err != nil || id.Version() != 7 || strings.TrimSpace(callID) == "" || len(callID) > 128 || strings.Contains(callID, "/") {
			writeError(w, r, 400, "INVALID", "expected UUIDv7 request_id and valid call_id")
			return
		}
		requestID = id.String()
		if create.FeedbackComment != nil {
			create.voiceCall.FeedbackComment = *create.FeedbackComment
		}
		hasUtterances, hasJobTurnIDs := create.Utterances != nil, create.JobTurnIDs != nil
		// Keep legacy receipt digests stable, distinguishing an explicit clear.
		if r.Method == http.MethodPost {
			body = struct {
				RequestID string `json:"request_id"`
				voiceCall
			}{requestID, create.voiceCall}
		}
		parts := []any{r.Method, callID, body, hasUtterances, hasJobTurnIDs}
		if create.FeedbackComment != nil && *create.FeedbackComment == "" {
			parts = append(parts, "clear_comment")
		}
		raw, _ := json.Marshal(parts)
		digest = sha256Hex(raw)
	}
	defer s.lockAccount(p.UserID)()
	ctx := r.Context()
	if err := s.importLegacyVoice(ctx, p.UserID, thread.ThreadID); err != nil {
		mapError(w, r, err)
		return
	}
	state, err := s.repo.LoadVoiceArchive(ctx, p.UserID, thread.ThreadID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	if state.Calls == nil {
		state.Calls = []voiceCall{}
	}
	if r.Method == http.MethodGet {
		for _, call := range state.Calls {
			s.ensureVoiceTitle(p.UserID, call, thread.LastEventSeq)
		}
		writeJSON(w, 200, map[string]any{"calls": state.Calls})
		return
	}
	index := slices.IndexFunc(state.Calls, func(c voiceCall) bool { return c.CallID == callID })
	if replay, err := state.Replay(requestID, digest); err != nil {
		mapError(w, r, err)
		return
	} else if replay != nil {
		if index >= 0 {
			s.ensureVoiceTitle(p.UserID, state.Calls[index], thread.LastEventSeq)
		}
		writeJSON(w, 200, replay)
		return
	}
	call := create.voiceCall
	if r.Method == http.MethodPatch {
		if index < 0 {
			mapError(w, r, seams.ErrNotFound)
			return
		}
		if patch.Title == nil && patch.Summary == nil && patch.Feedback == nil && patch.FeedbackComment == nil {
			writeError(w, r, 400, "INVALID", "empty call patch")
			return
		}
		call = state.Calls[index]
		if patch.Title != nil {
			call.Title = *patch.Title
		}
		if patch.Summary != nil {
			call.Summary = *patch.Summary
		}
		if patch.FeedbackComment != nil {
			call.FeedbackComment = *patch.FeedbackComment
		}
		if patch.Feedback != nil {
			call.Feedback = *patch.Feedback
		}
	} else {
		call.ThreadID, call.BotID = thread.ThreadID, thread.OwnerBotID
		if call.BotID == "" {
			bot, err := s.repo.GetBotByThread(r.Context(), thread.ThreadID)
			if err != nil {
				mapError(w, r, err)
				return
			}
			call.BotID = bot.BotID
		}
		if call.StartedAt.IsZero() || call.Duration < 0 || len(call.TurnIDs) > 1000 || len(call.JobTurnIDs) > 1000 || call.EndedAt != nil && call.EndedAt.Before(call.StartedAt) {
			writeError(w, r, 400, "INVALID", "invalid call interval or membership")
			return
		}
		if call.EndedAt != nil {
			call.Duration = int64(call.EndedAt.Sub(call.StartedAt) / time.Second)
			if call.Status == "" {
				call.Status = "completed"
			}
		} else if call.Status == "" {
			call.Status = "active"
		}
		if index >= 0 {
			old := state.Calls[index]
			if !call.StartedAt.Truncate(time.Microsecond).Equal(old.StartedAt.Truncate(time.Microsecond)) || old.EndedAt != nil && call.EndedAt == nil {
				writeError(w, r, 409, "CONFLICT", "call cannot be restarted")
				return
			}
			if call.JobTurnIDs == nil {
				call.JobTurnIDs = old.JobTurnIDs
			}
			if call.Utterances == nil {
				call.Utterances = old.Utterances
			}
			if call.Timezone == "" {
				call.Timezone = old.Timezone
			}
			if create.FeedbackComment == nil {
				call.FeedbackComment = old.FeedbackComment
			}
			if call.Feedback == "" {
				call.Feedback = old.Feedback
			}
			if call.Title == "" {
				call.Title = old.Title
			}
			if call.Summary == "" {
				call.Summary = old.Summary
			}
			if call.TurnIDs == nil {
				call.TurnIDs = old.TurnIDs
			}
			call.PreserveCaptures(old.CaptureTurnIDs)
		}
		if call.TurnIDs == nil {
			call.TurnIDs = []string{}
		}
		seen := map[string]bool{}
		for i, c := range state.Calls {
			if i != index {
				for _, id := range slices.Concat(c.TurnIDs, c.JobTurnIDs) {
					seen[id] = true
				}
			}
		}
		for _, id := range slices.Concat(call.TurnIDs, call.JobTurnIDs) {
			if id == "" || seen[id] {
				writeError(w, r, 409, "CONFLICT", "invalid or repeated call turn")
				return
			}
			_, err := s.repo.GetTurnOrPending(r.Context(), p.UserID, thread.ThreadID, id)
			if err != nil {
				mapError(w, r, err)
				return
			}
			seen[id] = true
		}
	}
	if len(call.Timezone) > 128 || len(call.Utterances) > 500 || utf8.RuneCountInString(call.FeedbackComment) > 1000 {
		writeError(w, r, 400, "INVALID", "call annotations too large")
		return
	}
	if raw, _ := json.Marshal(call.Utterances); len(raw) > 128<<10 {
		writeError(w, r, 400, "INVALID", "call transcript too large")
		return
	}
	for _, u := range call.Utterances {
		if (u.Role != "user" && u.Role != "assistant") || u.PlayedMS < 0 || u.OffsetMS < 0 {
			writeError(w, r, 400, "INVALID", "invalid utterance")
			return
		}
	}
	if !slices.Contains([]string{"", "up", "down"}, call.Feedback) || len(call.Title) > 1024 || len(call.Summary) > 32768 || len(call.Status) > 64 {
		writeError(w, r, 400, "INVALID", "invalid call annotations")
		return
	}
	var old voiceCall
	if index >= 0 {
		old = state.Calls[index]
	}
	call.Revision = old.Revision + 1
	call.TitleStatus = ""
	if strings.TrimSpace(call.Title) != "" {
		call.TitleStatus = "ready"
	} else if call.EndedAt != nil && (len(call.Utterances) > 0 || strings.TrimSpace(call.Summary) != "" || len(call.TurnIDs) > 0) {
		call.Title = ""
		call.TitleStatus = "pending"
	}
	saved, err := s.repo.SaveVoiceCall(ctx, p.UserID, call, old.Revision, requestID, digest)
	if err != nil {
		mapError(w, r, err)
		return
	}
	s.ensureVoiceTitle(p.UserID, *saved, thread.LastEventSeq)
	writeJSON(w, 200, saved)
}

// A pod without the old speech volume can serve the shared archive directly.
func (s *PublicServer) importLegacyVoice(ctx context.Context, user, thread string) error {
	path := filepath.Join(s.speech.dir, "preferences", sha256Hex([]byte(user)), "voice-calls", sha256Hex([]byte(thread))+".json")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) || os.IsPermission(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var legacy voiceCallState
	if err = json.Unmarshal(data, &legacy); err != nil {
		return err
	}
	if err = s.repo.ImportVoiceArchive(ctx, user, thread, legacy); err != nil {
		return err
	}
	// Read-only volumes may retain the file. Import is idempotent across pods.
	_ = os.Rename(path, path+".migrated")
	return nil
}
