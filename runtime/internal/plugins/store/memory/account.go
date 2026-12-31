package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (s *Store) primaryConflict(b seams.Bot) bool {
	if !b.IsPrimary || (b.LifecycleStatus != "" && b.LifecycleStatus != "ACTIVE") {
		return false
	}
	for _, other := range s.bots {
		if other.UserID == b.UserID && other.BotID != b.BotID && other.IsPrimary && other.LifecycleStatus == "ACTIVE" {
			return true
		}
	}
	return false
}

func (s *Store) ListBotsByUser(ctx context.Context, u string, hidden bool) ([]seams.Bot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Bot
	for _, b := range s.bots {
		if b.UserID == u && b.LifecycleStatus != "REMOVED" && (hidden || !b.Hidden) {
			cp := cloneBot(*b)
			cp.ThreadPreview = s.botThreadPreviewLocked(cp.BotID, cmp.Or(cp.MainThreadID, cp.ThreadID))
			out = append(out, cp)
		}
	}
	slices.SortFunc(out, func(a, b seams.Bot) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.BotID, b.BotID))
	})
	return out, nil
}

func (s *Store) SetPrimaryBot(ctx context.Context, u, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.bots[id]; b == nil || b.UserID != u || b.LifecycleStatus != "ACTIVE" {
		return seams.ErrNotFound
	}
	for _, b := range s.bots {
		if b.UserID == u {
			b.IsPrimary = b.BotID == id
		}
	}
	return nil
}

func (s *Store) GetOrCreateProjectThread(ctx context.Context, u, session, id, key string) (*seams.Thread, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.bots[id]
	sess := s.sessions[session]
	if b == nil || b.UserID != u || b.LifecycleStatus != "ACTIVE" || sess == nil || sess.UserID != u {
		return nil, seams.ErrNotFound
	}
	if key == "" {
		return nil, seams.ErrConflict
	}
	for _, t := range s.threads {
		if t.UserID == u && t.OwnerBotID == id && t.WorkspaceBindingKey == key && t.LifecycleStatus == "ACTIVE" {
			cp := cloneThread(*t)
			return &cp, nil
		}
	}
	t := seams.Thread{ThreadID: uuid.NewString(), UserID: u, SessionID: session, AgentName: b.Slug, OwnerBotID: id, WorkspaceBindingKey: key, Kind: "BOT_PROJECT", LifecycleStatus: "ACTIVE", CreatedAt: s.currentTime()}
	s.threads[t.ThreadID] = &t
	cp := t
	return &cp, nil
}

func (s *Store) AppendUserFeed(ctx context.Context, u, kind string, payload []byte) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.appendUserFeedLocked(u, kind, payload)
}

func (s *Store) appendUserFeedLocked(u, kind string, payload []byte) (int64, error) {
	if len(payload) == 0 {
		payload = []byte(`{}`)
	}
	if !json.Valid(payload) {
		return 0, seams.ErrConflict
	}
	seq := int64(len(s.feeds[u])) + 1
	s.feeds[u] = append(s.feeds[u], seams.UserFeedEvent{UserID: u, FeedSeq: seq, Kind: kind, Payload: cloneBytes(payload), CreatedAt: s.currentTime()})
	return seq, nil
}

func (s *Store) ListUserFeed(ctx context.Context, u string, after int64, limit int) ([]seams.UserFeedEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	feed := s.feeds[u]
	start := min(max(after, 0), int64(len(feed)))
	out := slices.Clone(limited(feed[start:], limit))
	for i := range out {
		out[i].Payload = cloneBytes(out[i].Payload)
	}
	return out, nil
}

func (s *Store) LatestUserFeedSeq(ctx context.Context, u string) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return int64(len(s.feeds[u])), nil
}

func limited[T any](items []T, limit int) []T {
	if limit > 0 && limit < len(items) {
		return items[:limit]
	}
	return items
}

func (s *Store) GetUserComputer(ctx context.Context, u string) (*seams.UserComputer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	c, ok := s.computers[u]
	if !ok {
		return nil, seams.ErrNotFound
	}
	return &c, nil
}

func (s *Store) UpsertUserComputer(ctx context.Context, c seams.UserComputer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.CloudWorkspaceID != "" {
		if w := s.workspaces[c.CloudWorkspaceID]; w == nil || w.UserID != c.UserID {
			return seams.ErrNotFound
		}
		for u, other := range s.computers {
			if u != c.UserID && other.CloudWorkspaceID == c.CloudWorkspaceID {
				return seams.ErrConflict
			}
		}
	}
	c.State = cmp.Or(c.State, "STOPPED")
	c.UpdatedAt = s.currentTime()
	s.computers[c.UserID] = c
	return nil
}

func (s *Store) ownsBot(u, id string) bool { return s.bots[id] != nil && s.bots[id].UserID == u }

func (s *Store) CreateBotDispatch(ctx context.Context, d seams.BotDispatch) (*seams.BotDispatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.ownsBot(d.UserID, d.SenderBotID) || !s.ownsBot(d.UserID, d.TargetBotID) {
		return nil, seams.ErrNotFound
	}
	for _, prev := range s.dispatches {
		if prev.SenderBotID == d.SenderBotID && prev.RequestID == d.RequestID {
			return &prev, nil
		}
	}
	if d.DispatchID == "" {
		d.DispatchID = uuid.NewString()
	}
	if _, ok := s.dispatches[d.DispatchID]; ok {
		return nil, seams.ErrConflict
	}
	d.Status = cmp.Or(d.Status, "QUEUED")
	d.CreatedAt = s.currentTime()
	d.UpdatedAt = d.CreatedAt
	s.dispatches[d.DispatchID] = d
	return &d, nil
}

func (s *Store) GetBotDispatch(ctx context.Context, id string) (*seams.BotDispatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	d, ok := s.dispatches[id]
	if !ok {
		return nil, seams.ErrNotFound
	}
	return &d, nil
}

func (s *Store) UpdateBotDispatch(ctx context.Context, d seams.BotDispatch, marker ...seams.PeerWrite) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	prev, ok := s.dispatches[d.DispatchID]
	if !ok || prev.UserID != d.UserID {
		return seams.ErrNotFound
	}
	if prev.Status != "QUEUED" && prev.Status != "RUNNING" {
		return seams.ErrConflict
	}
	if d.Status == "RUNNING" && ((prev.DeadlineAt != nil && !s.currentTime().Before(*prev.DeadlineAt)) ||
		(prev.TargetTurnID != "" && prev.TargetTurnID != d.TargetTurnID)) {
		return seams.ErrConflict
	}
	if len(marker) > 0 {
		m := marker[0]
		if m.Guard.ThreadID != m.Event.ThreadID || m.Event.UserID != d.UserID || m.Event.TurnID != d.TargetTurnID {
			return seams.ErrForbidden
		}
		if err := s.verifyGuardLocked(&m.Guard); err != nil {
			return err
		}
		if _, err := s.appendThreadEventLocked(m.Event); err != nil {
			return err
		}
	}
	prev.Status, prev.ResultSummary, prev.TargetTurnID, prev.UpdatedAt = d.Status, d.ResultSummary, d.TargetTurnID, s.currentTime()
	if d.ReportArtifactID != "" {
		prev.ReportArtifactID = d.ReportArtifactID
	}
	if d.SharedPath != "" {
		prev.SharedPath = d.SharedPath
	}
	if d.DeadlineAt != nil {
		prev.DeadlineAt = cloneTimePtr(d.DeadlineAt)
	}
	if d.OutcomeCode != "" {
		prev.OutcomeCode = d.OutcomeCode
	}
	s.dispatches[d.DispatchID] = prev
	return nil
}

func (s *Store) ListBotDispatchesByTarget(ctx context.Context, userID, targetBotID string) ([]seams.BotDispatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.BotDispatch
	for _, d := range s.dispatches {
		if d.UserID == userID && d.TargetBotID == targetBotID && (d.Status == "QUEUED" || d.Status == "RUNNING") {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b seams.BotDispatch) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Compare(b.CreatedAt)
		}
		return cmp.Compare(a.DispatchID, b.DispatchID)
	})
	return out, nil
}

func (s *Store) ListBotDispatchesBySourceTurn(ctx context.Context, userID, sourceTurnID string) ([]seams.BotDispatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.BotDispatch
	for _, d := range s.dispatches {
		if d.UserID == userID && d.SourceTurnID == sourceTurnID {
			out = append(out, d)
		}
	}
	slices.SortFunc(out, func(a, b seams.BotDispatch) int {
		if !a.CreatedAt.Equal(b.CreatedAt) {
			return a.CreatedAt.Compare(b.CreatedAt)
		}
		return cmp.Compare(a.DispatchID, b.DispatchID)
	})
	return out, nil
}

func (s *Store) ListUserMemories(ctx context.Context, u, scope, bot, q string, limit int, kinds ...string) ([]seams.UserMemory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.UserMemory
	q = strings.ToLower(q)
	for _, m := range s.memories {
		if m.UserID != u || m.DeletedAt != nil || scope != "" && scope != m.Scope || bot != "" && bot != m.BotID {
			continue
		}
		if len(kinds) > 0 && !slices.Contains(kinds, m.Kind) {
			continue
		}
		if strings.Contains(strings.ToLower(m.Key), q) || strings.Contains(strings.ToLower(m.Content), q) {
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b seams.UserMemory) int {
		return cmp.Or(b.UpdatedAt.Compare(a.UpdatedAt), strings.Compare(a.MemoryID, b.MemoryID))
	})
	return limited(out, limit), nil
}

func (s *Store) UpsertUserMemory(ctx context.Context, m seams.UserMemory) (*seams.UserMemory, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.upsertMemoryLocked(m)
}

func (s *Store) upsertMemoryLocked(m seams.UserMemory) (*seams.UserMemory, error) {
	if m.BotID != "" && !s.ownsBot(m.UserID, m.BotID) {
		return nil, seams.ErrNotFound
	}
	m.Scope = cmp.Or(m.Scope, "USER")
	m.Kind = cmp.Or(m.Kind, "FACT")
	if m.Kind != "RULE" && m.Kind != "FACT" {
		return nil, seams.ErrConflict
	}
	for _, old := range s.memories {
		if old.UserID == m.UserID && old.DeletedAt == nil && old.Scope == m.Scope && old.BotID == m.BotID && strings.ToLower(old.Key) == strings.ToLower(m.Key) {
			if m.MemoryID != "" && m.MemoryID != old.MemoryID {
				return nil, seams.ErrConflict
			}
			m.MemoryID = old.MemoryID
			break
		}
	}
	if m.MemoryID == "" {
		m.MemoryID = uuid.NewString()
	}
	m.UpdatedAt = s.currentTime()
	m.CreatedAt = m.UpdatedAt
	m.Revision = 1
	m.DeletedAt = nil
	if old, ok := s.memories[m.MemoryID]; ok {
		if old.UserID != m.UserID || old.DeletedAt != nil {
			return nil, seams.ErrNotFound
		}
		m.CreatedAt = old.CreatedAt
		m.Revision = old.Revision + 1
	}
	s.memories[m.MemoryID] = m
	return &m, nil
}

func (s *Store) DeleteUserMemory(ctx context.Context, u, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	m, ok := s.memories[id]
	if !ok || m.UserID != u || m.DeletedAt != nil {
		return seams.ErrNotFound
	}
	now := s.currentTime()
	m.UpdatedAt = now
	m.DeletedAt = &now
	m.Revision++
	s.memories[id] = m
	return nil
}

func cloneRoutine(r seams.Routine) seams.Routine { r.LastFireAt = cloneTimePtr(r.LastFireAt); return r }

func (s *Store) ListRoutines(ctx context.Context, u, bot string) ([]seams.Routine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Routine
	for _, r := range s.routines {
		if r.UserID == u && (bot == "" || bot == r.BotID) {
			out = append(out, cloneRoutine(r))
		}
	}
	slices.SortFunc(out, func(a, b seams.Routine) int {
		return cmp.Or(a.CreatedAt.Compare(b.CreatedAt), strings.Compare(a.RoutineID, b.RoutineID))
	})
	return out, nil
}

func (s *Store) GetRoutine(ctx context.Context, u, id string) (*seams.Routine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	r, ok := s.routines[id]
	if !ok || r.UserID != u {
		return nil, seams.ErrNotFound
	}
	cp := cloneRoutine(r)
	return &cp, nil
}

func (s *Store) CreateRoutine(ctx context.Context, r seams.Routine) (*seams.Routine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.createRoutineLocked(r)
}
func (s *Store) createRoutineLocked(r seams.Routine) (*seams.Routine, error) {
	if !s.ownsBot(r.UserID, r.BotID) {
		return nil, seams.ErrNotFound
	}
	if r.RoutineID == "" {
		r.RoutineID = uuid.NewString()
	}
	if _, ok := s.routines[r.RoutineID]; ok {
		return nil, seams.ErrConflict
	}
	r.Timezone = cmp.Or(r.Timezone, "Asia/Shanghai")
	r.ExecutionHint = cmp.Or(r.ExecutionHint, "CLOUD")
	r.CreatedAt = s.currentTime()
	r.Revision = 1
	s.routines[r.RoutineID] = cloneRoutine(r)
	return &r, nil
}

func (s *Store) UpdateRoutine(ctx context.Context, r seams.Routine) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, ok := s.routines[r.RoutineID]
	if !ok || old.UserID != r.UserID || !s.ownsBot(r.UserID, r.BotID) {
		return seams.ErrNotFound
	}
	r.CreatedAt = old.CreatedAt
	r.Revision = old.Revision + 1
	s.routines[r.RoutineID] = cloneRoutine(r)
	return nil
}

func (s *Store) DeleteRoutine(ctx context.Context, u, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.routines[id]; !ok || r.UserID != u {
		return seams.ErrNotFound
	}
	delete(s.routines, id)
	delete(s.routineRuns, id)
	return nil
}

func (s *Store) ListDueRoutines(ctx context.Context, now time.Time, limit int) ([]seams.Routine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.Routine
	for _, r := range s.routines {
		if r.Enabled && !r.NextFireAt.After(now) {
			out = append(out, cloneRoutine(r))
		}
	}
	slices.SortFunc(out, func(a, b seams.Routine) int {
		return cmp.Or(a.NextFireAt.Compare(b.NextFireAt), strings.Compare(a.RoutineID, b.RoutineID))
	})
	return limited(out, limit), nil
}

func (s *Store) RecordRoutineRun(ctx context.Context, r seams.RoutineRun) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.routines[r.RoutineID]; !ok {
		return false, seams.ErrNotFound
	}
	runs := s.routineRuns[r.RoutineID]
	if runs == nil {
		runs = make(map[int64]seams.RoutineRun)
		s.routineRuns[r.RoutineID] = runs
	}
	key := r.ScheduledAt.UnixMicro()
	if _, ok := runs[key]; ok {
		return false, nil
	}
	r.CreatedAt = s.currentTime()
	runs[key] = r
	return true, nil
}

func (s *Store) ListUserWebhooks(ctx context.Context, u string) ([]seams.UserWebhook, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.UserWebhook
	for _, w := range s.webhooks {
		if w.UserID == u {
			out = append(out, w)
		}
	}
	slices.SortFunc(out, func(a, b seams.UserWebhook) int { return strings.Compare(a.WebhookID, b.WebhookID) })
	return out, nil
}

func (s *Store) DeleteUserWebhook(ctx context.Context, u, id string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if h, ok := s.webhooks[id]; !ok || h.UserID != u {
		return seams.ErrNotFound
	}
	delete(s.webhooks, id)
	return nil
}

func (s *Store) UpsertUserWebhook(ctx context.Context, w seams.UserWebhook) (*seams.UserWebhook, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.WebhookID == "" {
		w.WebhookID = uuid.NewString()
	}
	if old, ok := s.webhooks[w.WebhookID]; ok && old.UserID != w.UserID {
		return nil, seams.ErrNotFound
	}
	w.UpdatedAt = s.currentTime()
	s.webhooks[w.WebhookID] = w
	return &w, nil
}

func (s *Store) EnqueueNotification(ctx context.Context, n seams.NotificationItem) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if n.NotifID == "" {
		n.NotifID = uuid.NewString()
	}
	if _, ok := s.notifications[n.NotifID]; ok {
		return seams.ErrConflict
	}
	n.CreatedAt = s.currentTime()
	if n.NextTryAt.IsZero() {
		n.NextTryAt = n.CreatedAt
	}
	n.DeliveredAt = nil
	if len(n.Payload) == 0 {
		n.Payload = []byte(`{}`)
	}
	if !json.Valid(n.Payload) {
		return seams.ErrConflict
	}
	n.Payload = cloneBytes(n.Payload)
	s.enqueueNotificationLocked(n, true)
	return nil
}

func (s *Store) notifyLocked(n seams.NotificationItem) {
	if n.NotifID == "" {
		return
	}
	n.CreatedAt = s.currentTime()
	n.NextTryAt = n.CreatedAt
	s.enqueueNotificationLocked(n, false)
}

func (s *Store) enqueueNotificationLocked(n seams.NotificationItem, manual bool) {
	var ids []string
	for _, h := range s.webhooks {
		if h.UserID == n.UserID && h.Enabled {
			ids = append(ids, h.WebhookID)
		}
	}
	slices.Sort(ids)
	if manual && len(ids) == 0 {
		ids = append(ids, "")
	}
	for idx, id := range ids {
		row := n
		row.WebhookID = id
		if !manual || idx != 0 {
			row.NotifID += ":" + id
		}
		if _, exists := s.notifications[row.NotifID]; !exists {
			s.notifications[row.NotifID] = row
		}
	}
}

func (s *Store) ClaimNotification(ctx context.Context, id string, attempts int, now, retryAt time.Time) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.notifications[id]
	if !ok || n.DeliveredAt != nil || n.Attempts != attempts || n.NextTryAt.After(now) {
		return false, nil
	}
	n.Attempts++
	n.NextTryAt = retryAt
	s.notifications[id] = n
	return true, nil
}

func (s *Store) ListPendingNotifications(ctx context.Context, now time.Time, limit int) ([]seams.NotificationItem, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	var out []seams.NotificationItem
	for _, n := range s.notifications {
		if n.DeliveredAt == nil && !n.NextTryAt.After(now) {
			n.Payload = cloneBytes(n.Payload)
			out = append(out, n)
		}
	}
	slices.SortFunc(out, func(a, b seams.NotificationItem) int {
		return cmp.Or(a.NextTryAt.Compare(b.NextTryAt), strings.Compare(a.NotifID, b.NotifID))
	})
	return limited(out, limit), nil
}

func (s *Store) MarkNotificationDelivered(ctx context.Context, id string, at time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	n, ok := s.notifications[id]
	if !ok {
		return seams.ErrNotFound
	}
	if n.DeliveredAt == nil {
		n.DeliveredAt = &at
		s.notifications[id] = n
	}
	return nil
}
