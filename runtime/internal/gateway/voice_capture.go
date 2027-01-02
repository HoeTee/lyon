package gateway

import (
	"context"
	"encoding/json"
	"time"

	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// Presigning precedes the direct PUT. Wait for a readable crop, giving an
// explicit bridge SUBMIT first choice of the question and request ID.
func (s *PublicServer) watchVoiceCapture(ctx context.Context, art seams.Artifact) {
	target, err := s.repo.ActiveVoiceTarget(ctx, art.UserID, art.SessionID)
	if err != nil {
		return
	}
	s.voiceTitleMu.Lock()
	defer s.voiceTitleMu.Unlock()
	select {
	case <-s.shutdownCh:
		return
	default:
	}
	select {
	case s.voiceCaptureSlots <- struct{}{}:
	default:
		return
	}
	s.voiceCaptures.Add(1)
	go func() {
		defer s.voiceCaptures.Done()
		defer func() { <-s.voiceCaptureSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		tick := time.NewTicker(750 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-s.shutdownCh:
				return
			case <-tick.C:
			}
			if data, mime := core.ReadPromptImage(ctx, s.artifacts, art.UserID, &art, 4<<20); data == nil || mime != "image/png" {
				continue
			}
			select {
			case <-s.shutdownCh:
				return
			default:
			}
			s.submitVoiceCapture(ctx, art, target)
			return
		}
	}()
}

func (s *PublicServer) submitVoiceCapture(ctx context.Context, art seams.Artifact, target seams.VoiceTarget) {
	payload, _ := json.Marshal(createTurnReq{Input: "Briefly describe what I just pointed at.", ExecutionHint: "AUTO", Options: map[string]any{"voice_mode": true}, AttachmentArtifactIDs: []string{art.ArtifactID}})
	turnID := newID("tn")
	_, inserted, err := s.repo.EnqueueControl(ctx, seams.ControlInboxItem{
		VoiceCapture: &seams.VoiceCapture{VoiceTarget: target, SessionID: art.SessionID, ArtifactID: art.ArtifactID},
		UserID:       art.UserID, ThreadID: target.ThreadID, TurnID: turnID,
		RequestID: seams.VoiceCapturePrefix + art.ArtifactID, Kind: "SUBMIT", SenderKind: "HUMAN", SenderID: art.UserID,
		Payload: payload, Status: "PENDING", CreatedAt: time.Now().UTC(),
	})
	if err == nil && inserted {
		s.wakeThread(ctx, art.UserID, art.SessionID, target.ThreadID, turnID, "WAKE_UP", 0, "")
	}
}
