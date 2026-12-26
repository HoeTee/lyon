package gateway

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type voiceCall struct {
	CallID    string     `json:"call_id"`
	ThreadID  string     `json:"thread_id"`
	BotID     string     `json:"bot_id"`
	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at"`
	Duration  int64      `json:"duration_sec"`
	Status    string     `json:"status"`
	Title     string     `json:"title"`
	Summary   string     `json:"summary"`
	TurnIDs   []string   `json:"turn_ids"`
	Feedback  string     `json:"feedback"`
}

type voiceReceipt struct {
	Digest string    `json:"digest"`
	Call   voiceCall `json:"call"`
}

type voiceCallState struct {
	Calls    []voiceCall             `json:"calls"`
	Receipts map[string]voiceReceipt `json:"receipts"`
}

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
	path := filepath.Join(s.speech.dir, "preferences", sha256Hex([]byte(p.UserID)), "voice-calls", sha256Hex([]byte(thread.ThreadID))+".json")
	var create struct {
		RequestID string `json:"request_id"`
		voiceCall
	}
	var patch struct {
		RequestID string  `json:"request_id"`
		Feedback  *string `json:"feedback"`
		Title     *string `json:"title"`
		Summary   *string `json:"summary"`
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
		raw, _ := json.Marshal([]any{r.Method, callID, body})
		digest = sha256Hex(raw)
	}
	defer s.lockAccount(p.UserID)()
	state := voiceCallState{Calls: []voiceCall{}, Receipts: map[string]voiceReceipt{}}
	data, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) || err == nil && json.Unmarshal(data, &state) != nil {
		writeError(w, r, 500, "INTERNAL", "cannot read voice calls")
		return
	}
	if r.Method == http.MethodGet {
		writeJSON(w, 200, map[string]any{"calls": state.Calls})
		return
	}
	if receipt, ok := state.Receipts[requestID]; ok {
		if receipt.Digest != digest {
			writeError(w, r, 409, "CONFLICT", "request_id already used")
			return
		}
		writeJSON(w, 200, receipt.Call)
		return
	}
	index := slices.IndexFunc(state.Calls, func(c voiceCall) bool { return c.CallID == callID })
	call := create.voiceCall
	if r.Method == http.MethodPatch {
		if index < 0 {
			mapError(w, r, seams.ErrNotFound)
			return
		}
		if patch.Title == nil && patch.Summary == nil && patch.Feedback == nil {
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
		if call.StartedAt.IsZero() || call.Duration < 0 || len(call.TurnIDs) > 1000 || call.EndedAt != nil && call.EndedAt.Before(call.StartedAt) {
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
			if !call.StartedAt.Equal(old.StartedAt) || old.EndedAt != nil && call.EndedAt == nil {
				writeError(w, r, 409, "CONFLICT", "call cannot be restarted")
				return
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
		}
		if call.TurnIDs == nil {
			call.TurnIDs = []string{}
		}
		seen := map[string]bool{}
		for i, c := range state.Calls {
			if i != index {
				for _, id := range c.TurnIDs {
					seen[id] = true
				}
			}
		}
		for _, id := range call.TurnIDs {
			if id == "" || seen[id] {
				writeError(w, r, 409, "CONFLICT", "invalid or repeated call turn")
				return
			}
			turn, err := s.repo.GetTurn(r.Context(), id)
			if err != nil {
				mapError(w, r, err)
				return
			}
			if turn.ThreadID != thread.ThreadID || turn.UserID != p.UserID {
				mapError(w, r, seams.ErrNotFound)
				return
			}
			seen[id] = true
		}
	}
	if !slices.Contains([]string{"", "up", "down"}, call.Feedback) || len(call.Title) > 1024 || len(call.Summary) > 32768 || len(call.Status) > 64 {
		writeError(w, r, 400, "INVALID", "invalid call annotations")
		return
	}
	if index < 0 {
		state.Calls = append(state.Calls, call)
		slices.SortStableFunc(state.Calls, func(a, b voiceCall) int { return a.StartedAt.Compare(b.StartedAt) })
	} else {
		state.Calls[index] = call
	}
	state.Receipts[requestID] = voiceReceipt{digest, call}
	if saveSpeechJSON(path, state) != nil {
		writeError(w, r, 500, "INTERNAL", "cannot save voice call")
		return
	}
	writeJSON(w, 200, call)
}
