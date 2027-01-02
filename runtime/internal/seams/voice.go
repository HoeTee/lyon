package seams

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"
)

type VoiceCallUtterance struct {
	ID          string `json:"id"`
	Role        string `json:"role"`
	Text        string `json:"text"`
	Interrupted bool   `json:"interrupted"`
	PlayedMS    int    `json:"played_ms"`
	OffsetMS    int    `json:"offset_ms"`
}

type VoiceTarget struct {
	ThreadID, BotID, CallID string
}

// VoiceCapture fences a deferred submission against hangup or a different call.
type VoiceCapture struct {
	VoiceTarget
	SessionID, ArtifactID string
}

const VoiceCapturePrefix = "voice-point:"

// Both bridge and watcher submissions claim point attachments in the inbox.
func (item ControlInboxItem) CaptureKeys() []string {
	if item.VoiceCapture != nil {
		return []string{item.VoiceCapture.ArtifactID}
	}
	return item.PointArtifactIDs
}

type VoiceCall struct {
	CallID          string               `json:"call_id"`
	ThreadID        string               `json:"thread_id"`
	BotID           string               `json:"bot_id"`
	Timezone        string               `json:"timezone,omitempty"`
	StartedAt       time.Time            `json:"started_at"`
	EndedAt         *time.Time           `json:"ended_at"`
	Duration        int64                `json:"duration_sec"`
	Status          string               `json:"status"`
	Title           string               `json:"title"`
	Summary         string               `json:"summary"`
	TurnIDs         []string             `json:"turn_ids"`
	CaptureTurnIDs  []string             `json:"-"`
	Feedback        string               `json:"feedback"`
	Utterances      []VoiceCallUtterance `json:"utterances,omitempty"`
	FeedbackComment string               `json:"feedback_comment,omitempty"`
	TitleStatus     string               `json:"title_status,omitempty"`
	Revision        int                  `json:"revision,omitempty"`
	JobTurnIDs      []string             `json:"job_turn_ids,omitempty"`
}

type VoiceCallReceipt struct {
	Digest         string    `json:"digest"`
	Call           VoiceCall `json:"call"`
	TranscriptHash string    `json:"transcript_hash,omitempty"`
}

type VoiceArchive struct {
	Calls        []VoiceCall                 `json:"calls"`
	Receipts     map[string]VoiceCallReceipt `json:"receipts"`
	ReceiptOrder []string                    `json:"receipt_order,omitempty"`
}

func transcriptHash(u []VoiceCallUtterance) string {
	if len(u) == 0 {
		return ""
	}
	raw, _ := json.Marshal(u)
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func (state *VoiceArchive) Remember(id, digest string, call VoiceCall) {
	state.AddReceipt(id, VoiceCallReceipt{Digest: digest, Call: call})
}

func (state *VoiceArchive) AddReceipt(id string, receipt VoiceCallReceipt) {
	const limit = 64
	if state.Receipts == nil {
		state.Receipts = make(map[string]VoiceCallReceipt)
	}
	if len(receipt.Call.Utterances) > 0 {
		receipt.TranscriptHash = transcriptHash(receipt.Call.Utterances)
		receipt.Call.Utterances = nil
	}
	for len(state.ReceiptOrder) >= limit {
		delete(state.Receipts, state.ReceiptOrder[0])
		state.ReceiptOrder = state.ReceiptOrder[1:]
	}
	state.ReceiptOrder = append(state.ReceiptOrder, id)
	state.Receipts[id] = receipt
}

// Replay restores a transcript only if the current bytes still match this receipt.
func (a VoiceArchive) Replay(id, digest string) (*VoiceCall, error) {
	r, ok := a.Receipts[id]
	if !ok || id == "" {
		return nil, nil
	}
	if r.Digest != digest {
		return nil, ErrConflict
	}
	for _, c := range a.Calls {
		if c.CallID == r.Call.CallID && r.TranscriptHash != "" && r.TranscriptHash == transcriptHash(c.Utterances) {
			r.Call.Utterances = c.Utterances
			break
		}
	}
	return &r.Call, nil
}

// Client snapshots can predate a watcher submission, even at hangup.
func (c *VoiceCall) PreserveCaptures(ids []string) {
	c.CaptureTurnIDs = slices.Clone(ids)
	for _, id := range ids {
		if !slices.Contains(c.TurnIDs, id) {
			c.TurnIDs = append(c.TurnIDs, id)
		}
	}
}

func (c VoiceCall) Clone() VoiceCall {
	c.CaptureTurnIDs = slices.Clone(c.CaptureTurnIDs)
	c.TurnIDs = slices.Clone(c.TurnIDs)
	c.JobTurnIDs = slices.Clone(c.JobTurnIDs)
	c.Utterances = slices.Clone(c.Utterances)
	if c.EndedAt != nil {
		end := *c.EndedAt
		c.EndedAt = &end
	}
	return c
}

func (a VoiceArchive) Clone() VoiceArchive {
	a.Calls = slices.Clone(a.Calls)
	for i, c := range a.Calls {
		a.Calls[i] = c.Clone()
	}
	a.ReceiptOrder = slices.Clone(a.ReceiptOrder)
	a.Receipts = maps.Clone(a.Receipts)
	for id, r := range a.Receipts {
		r.Call = r.Call.Clone()
		a.Receipts[id] = r
	}
	return a
}

// MissingFrom allows an old volume to join a populated account without
// reverting newer revisions or reviving receipts for already imported calls.
func (a VoiceArchive) MissingFrom(thread string, current []VoiceCall) (VoiceArchive, error) {
	var out VoiceArchive
	existing := make(map[string]VoiceCall, len(current))
	owners := map[string]string{}
	for _, c := range current {
		existing[c.CallID] = c
		for _, turn := range slices.Concat(c.TurnIDs, c.JobTurnIDs) {
			owners[turn] = c.CallID
		}
	}
	imported := map[string]bool{}
	for _, c := range a.Calls {
		for _, turn := range slices.Concat(c.TurnIDs, c.JobTurnIDs) {
			if owner, ok := owners[turn]; ok && owner != c.CallID {
				return VoiceArchive{}, ErrConflict
			}
			owners[turn] = c.CallID
		}
		if old, ok := existing[c.CallID]; ok {
			// A newer stored call may have appended to the legacy transcript.
			if c.Revision > old.Revision || len(c.Utterances) > len(old.Utterances) ||
				(c.Revision == old.Revision && len(c.Utterances) != len(old.Utterances)) ||
				!slices.Equal(c.Utterances, old.Utterances[:len(c.Utterances)]) {
				return VoiceArchive{}, ErrConflict
			}
			continue
		}
		c.ThreadID = thread
		existing[c.CallID] = c
		out.Calls = append(out.Calls, c)
		imported[c.CallID] = true
	}
	if len(a.ReceiptOrder) == 0 {
		a.ReceiptOrder = slices.Sorted(maps.Keys(a.Receipts))
	}
	for _, id := range a.ReceiptOrder {
		if r, ok := a.Receipts[id]; ok && imported[r.Call.CallID] {
			r.Call.ThreadID = thread
			out.AddReceipt(id, r)
		}
	}
	return out, nil
}
