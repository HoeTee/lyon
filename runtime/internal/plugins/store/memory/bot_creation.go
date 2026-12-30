package memory

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type botReceipt struct {
	digest   string
	response json.RawMessage
}

func (s *Store) receiptLocked(key [3]string, digest string) (json.RawMessage, error) {
	r, ok := s.botReceipts[key]
	if !ok {
		return nil, seams.ErrNotFound
	}
	if r.digest != digest {
		return nil, seams.ErrConflict
	}
	return bytes.Clone(r.response), nil
}

func (s *Store) BotCreationReceipt(ctx context.Context, uid, scope, id, digest string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.receiptLocked([3]string{uid, scope, id}, digest)
}

func (s *Store) CommitBotCreation(ctx context.Context, c seams.BotCreation) (json.RawMessage, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := c.Bot
	key := [3]string{b.UserID, c.Scope, c.RequestID}
	if raw, err := s.receiptLocked(key, c.Digest); err != seams.ErrNotFound {
		return raw, false, err
	}
	sess := s.sessions[b.SessionID]
	if sess == nil || sess.UserID != b.UserID || sess.Status == "DELETED" {
		return nil, false, seams.ErrNotFound
	}
	active := 0
	for _, existing := range s.bots {
		if existing.SessionID == b.SessionID && existing.UserID == b.UserID && existing.LifecycleStatus != "REMOVED" {
			active++
		}
	}
	if active >= c.MaxBotsPerSession {
		return nil, false, seams.ErrQuotaExceeded
	}
	if err := s.createBotLocked(b, c.Thread); err != nil {
		return nil, false, err
	}
	var routines, memories []string
	rollback := func() {
		delete(s.bots, b.BotID)
		delete(s.threads, c.Thread.ThreadID)
		for _, id := range routines {
			delete(s.routines, id)
		}
		for _, id := range memories {
			delete(s.memories, id)
		}
	}
	for _, m := range c.Memories {
		m.UserID, m.BotID, m.Scope = b.UserID, b.BotID, "BOT"
		if _, ok := s.memories[m.MemoryID]; ok {
			rollback()
			return nil, false, seams.ErrConflict
		}
		saved, err := s.upsertMemoryLocked(m)
		if err != nil {
			rollback()
			return nil, false, err
		}
		memories = append(memories, saved.MemoryID)
	}
	for _, r := range c.Routines {
		r.UserID, r.BotID = b.UserID, b.BotID
		saved, err := s.createRoutineLocked(r)
		if err != nil {
			rollback()
			return nil, false, err
		}
		routines = append(routines, saved.RoutineID)
	}
	s.botReceipts[key] = botReceipt{c.Digest, bytes.Clone(c.Response)}
	return c.Response, true, nil
}
