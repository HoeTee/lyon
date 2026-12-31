package memory

import (
	"context"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func (s *Store) GetAccountPreferences(ctx context.Context, u string) (*seams.AccountPreferences, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	state, ok := s.preferences[u]
	if !ok {
		return nil, seams.ErrNotFound
	}
	p := state.Clone()
	return &p, nil
}

func (s *Store) SaveAccountPreferences(ctx context.Context, u string, req seams.PreferenceUpdate) (*seams.AccountPreferences, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	state, ok := s.preferences[u]
	if req.Initial != nil {
		if !ok {
			var err error
			state, err = req.Initial.Normalized()
			if err != nil {
				return nil, err
			}
			s.preferences[u] = state
		}
		p := state.Clone()
		return &p, nil
	}
	if !ok {
		state.AccountPreferences = seams.DefaultAccountPreferences()
		state.Receipts = make(map[string]seams.PreferenceReceipt)
	}
	if r, ok := state.Receipts[req.RequestID]; ok && req.RequestID != "" {
		if r.Digest != req.Digest {
			return nil, seams.ErrConflict
		}
		p := r.Value.Clone()
		return &p, nil
	}
	if err := state.Apply(req); err != nil {
		p := state.Clone()
		return &p, err
	}
	state.UpdatedAt = s.now().UTC().Format(time.RFC3339Nano)
	if req.RequestID != "" {
		state.Receipts[req.RequestID] = seams.PreferenceReceipt{Digest: req.Digest, Value: state.AccountPreferences}
	}
	s.preferences[u] = state
	p := state.Clone()
	return &p, nil
}
