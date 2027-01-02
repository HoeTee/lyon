package memory

import (
	"context"
	"slices"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func (s *Store) LoadVoiceArchive(ctx context.Context, u, t string) (*seams.VoiceArchive, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	a := s.voice[[2]string{u, t}].Clone()
	return &a, nil
}

func (s *Store) ActiveVoiceTarget(ctx context.Context, u, sid string) (seams.VoiceTarget, error) {
	if err := ctx.Err(); err != nil {
		return seams.VoiceTarget{}, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeVoiceTargetLocked(u, sid)
}

func (s *Store) activeVoiceTargetLocked(u, sid string) (seams.VoiceTarget, error) {
	if sess := s.sessions[sid]; sess == nil || sess.UserID != u || sess.Status != "OPEN" {
		return seams.VoiceTarget{}, seams.ErrNotFound
	}
	var target seams.VoiceTarget
	for _, th := range s.threads {
		if th.UserID != u || th.SessionID != sid || th.LifecycleStatus != "ACTIVE" {
			continue
		}
		for _, call := range s.voice[[2]string{u, th.ThreadID}].Calls {
			if call.EndedAt != nil || call.Status != "active" {
				continue
			}
			bot := s.botByThreadLocked(th.ThreadID)
			if bot == nil || bot.UserID != u || bot.BotID != call.BotID || bot.LifecycleStatus != "ACTIVE" {
				return seams.VoiceTarget{}, seams.ErrConflict
			}
			if target.CallID != "" {
				return seams.VoiceTarget{}, seams.ErrConflict
			}
			target = seams.VoiceTarget{ThreadID: th.ThreadID, BotID: call.BotID, CallID: call.CallID}
		}
	}
	if target.CallID == "" {
		return target, seams.ErrNotFound
	}
	return target, nil
}

func (s *Store) ListVoiceCalls(ctx context.Context, u, t string) ([]seams.VoiceCall, error) {
	a, err := s.LoadVoiceArchive(ctx, u, t)
	if err != nil {
		return nil, err
	}
	return a.Calls, nil
}

func (s *Store) ImportVoiceArchive(ctx context.Context, u, t string, a seams.VoiceArchive) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]string{u, t}
	current := s.voice[key]
	missing, err := a.MissingFrom(t, current.Calls)
	if err != nil || len(missing.Calls) == 0 {
		return err
	}
	missing = missing.Clone()
	current.Calls = append(current.Calls, missing.Calls...)
	slices.SortStableFunc(current.Calls, func(a, b seams.VoiceCall) int { return a.StartedAt.Compare(b.StartedAt) })
	for _, id := range missing.ReceiptOrder {
		if _, ok := current.Receipts[id]; !ok {
			current.AddReceipt(id, missing.Receipts[id])
		}
	}
	s.voice[key] = current
	return nil
}

func (s *Store) SaveVoiceCall(ctx context.Context, u string, c seams.VoiceCall, expected int, id, digest string) (*seams.VoiceCall, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := [2]string{u, c.ThreadID}
	a := s.voice[key]
	if replay, err := a.Replay(id, digest); err != nil || replay != nil {
		if replay != nil {
			copy := replay.Clone()
			return &copy, err
		}
		return nil, err
	}
	idx := -1
	revision := 0
	turns := map[string]bool{}
	for i, old := range a.Calls {
		if old.CallID == c.CallID {
			idx = i
			revision = old.Revision
			c.PreserveCaptures(old.CaptureTurnIDs)
			continue
		}
		for _, v := range slices.Concat(old.TurnIDs, old.JobTurnIDs) {
			turns[v] = true
		}
	}
	if revision != expected || c.Revision != expected+1 {
		return nil, seams.ErrConflict
	}
	for _, v := range slices.Concat(c.TurnIDs, c.JobTurnIDs) {
		if turns[v] {
			return nil, seams.ErrConflict
		}
		turns[v] = true
	}
	c = c.Clone()
	if idx < 0 {
		a.Calls = append(a.Calls, c)
		slices.SortStableFunc(a.Calls, func(x, y seams.VoiceCall) int { return x.StartedAt.Compare(y.StartedAt) })
	} else {
		a.Calls[idx] = c
	}
	if id != "" {
		a.Remember(id, digest, c)
	}
	s.voice[key] = a
	saved := c.Clone()
	return &saved, nil
}
