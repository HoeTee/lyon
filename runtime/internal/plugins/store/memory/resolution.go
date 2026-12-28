package memory

import (
	"context"
	"encoding/json"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// CommitResolution shares cancellation's lock. Check every fallible dependency
// before creating a proposal resource or changing either side of the decision.
func (s *Store) CommitResolution(ctx context.Context, res seams.InboxResolution) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	it := s.userInbox[res.Item.ItemID]
	c := res.Control
	if it == nil || it.Status != "OPEN" || it.UserID != res.Item.UserID || it.ThreadID != res.Item.ThreadID || it.SessionID != res.Item.SessionID || c.UserID != it.UserID || c.ThreadID != it.ThreadID || c.Kind != "RESPOND" {
		return seams.ErrConflict
	}
	if it.ThreadID != "" {
		if th := s.threads[it.ThreadID]; th == nil || th.UserID != it.UserID {
			return seams.ErrConflict
		}
		if _, exists := s.inboxByReq[inboxReqKey(it.ThreadID, c.RequestID)]; exists {
			return seams.ErrConflict
		}
	}
	inter := s.interactions[res.InteractionID]
	if res.InteractionID != "" && (inter == nil || inter.Status != "PENDING" || inter.UserID != it.UserID || inter.ThreadID != it.ThreadID) {
		return seams.ErrConflict
	}
	if len(res.Events) > 0 {
		if sess := s.sessions[it.SessionID]; sess == nil || sess.UserID != it.UserID {
			return seams.ErrConflict
		}
		for _, e := range res.Events {
			if !json.Valid(e.Payload) {
				return seams.ErrConflict
			}
		}
	}
	if res.Bot != nil {
		if res.Routine != nil {
			return seams.ErrConflict
		}
		if err := s.createBotLocked(*res.Bot, res.Thread); err != nil {
			return err
		}
	} else if res.Routine != nil {
		if _, err := s.createRoutineLocked(*res.Routine); err != nil {
			return err
		}
	}
	now := s.currentTime()
	if res.InteractionID != "" {
		inter.Status, inter.ResolvedBy, inter.ResolvedAt = "RESOLVED", it.UserID, &now
		inter.DecisionJSON = cloneBytes(c.Payload)
	}
	it.Status, it.ResolvedBy, it.ResolvedAt = "RESOLVED", it.UserID, &now
	if it.ThreadID != "" {
		_, _, _ = s.enqueueControlLocked(c, true)
	}
	for _, e := range res.Events {
		_, _ = s.appendSessionFeedLocked(it.UserID, it.SessionID, e.Kind, e.Payload)
		_, _ = s.appendUserFeedLocked(it.UserID, e.Kind, e.Payload)
	}
	return nil
}
