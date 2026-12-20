package gateway

import (
	"net/http"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type scheduleReq struct {
	RequestID     string  `json:"request_id"`
	Cron          *string `json:"cron_expr"`
	Timezone      *string `json:"timezone"`
	ExecutionHint *string `json:"execution_hint"`
	Prompt        *string `json:"prompt"`
	Enabled       *bool   `json:"enabled"`
	Expected      *int64  `json:"expected_revision"`
}

func (req scheduleReq) apply(rt *seams.Routine) error {
	if req.Expected != nil && *req.Expected != rt.Revision {
		return seams.ErrConflict
	}
	if req.Cron != nil {
		rt.CronExpr = *req.Cron
	}
	if req.Timezone != nil {
		rt.Timezone = *req.Timezone
	}
	if req.ExecutionHint != nil {
		rt.ExecutionHint = strings.ToUpper(*req.ExecutionHint)
	}
	if req.Prompt != nil {
		rt.Prompt = *req.Prompt
	}
	if req.Enabled != nil {
		rt.Enabled = *req.Enabled
	}
	if strings.TrimSpace(rt.Prompt) == "" {
		return invalid("prompt required")
	}
	switch rt.ExecutionHint {
	case "CLOUD", "LOCAL", "AUTO":
	default:
		return invalid("invalid execution_hint")
	}
	next, err := nextFire(rt.CronExpr, rt.Timezone, time.Now())
	if err != nil {
		return err
	}
	rt.NextFireAt = next
	return nil
}

func newRoutine(uid, bid string) seams.Routine {
	return seams.Routine{RoutineID: newID("rt"), UserID: uid, BotID: bid, Enabled: true, Timezone: "Asia/Shanghai", ExecutionHint: "CLOUD"}
}

func (s *PublicServer) handleSchedules(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := principalFromContext(ctx)
	if r.Method != http.MethodGet {
		if err := s.requireHumanOrigin(p); err != nil {
			mapError(w, r, err)
			return
		}
		defer s.lockAccount(p.UserID)()
	}
	rt := newRoutine(p.UserID, r.PathValue("bid"))
	if id := r.PathValue("id"); id != "" {
		existing, err := s.repo.GetRoutine(ctx, p.UserID, id)
		if err != nil {
			mapError(w, r, err)
			return
		}
		rt = *existing
	}
	bot, err := s.repo.GetBot(ctx, p.UserID, rt.BotID)
	if err != nil {
		mapError(w, r, err)
		return
	}
	switch r.Method {
	case http.MethodGet:
		items, err := s.repo.ListRoutines(ctx, p.UserID, bot.BotID)
		if err != nil {
			mapError(w, r, err)
			return
		}
		if items == nil {
			items = []seams.Routine{}
		}
		writeJSON(w, 200, map[string]any{"schedules": items})
		return
	case http.MethodDelete:
		err = s.repo.DeleteRoutine(ctx, p.UserID, rt.RoutineID)
	default:
		if bot.LifecycleStatus != "ACTIVE" {
			mapError(w, r, seams.ErrConflict)
			return
		}
		var req scheduleReq
		if err := decodeStrictJSON(r, &req, false); err != nil {
			writeError(w, r, 400, "INVALID", err.Error())
			return
		}
		if err := req.apply(&rt); err != nil {
			mapError(w, r, err)
			return
		}
		if r.Method == http.MethodPost {
			var saved *seams.Routine
			saved, err = s.repo.CreateRoutine(ctx, rt)
			if err == nil {
				rt = *saved
			}
		} else {
			err = s.repo.UpdateRoutine(ctx, rt)
			rt.Revision++
		}
	}
	if err != nil {
		mapError(w, r, err)
		return
	}
	s.appendSessionFeed(ctx, p.UserID, bot.SessionID, "schedule.updated", map[string]any{"bot_id": rt.BotID, "routine_id": rt.RoutineID, "deleted": r.Method == http.MethodDelete, "enabled": rt.Enabled})
	switch r.Method {
	case http.MethodDelete:
		w.WriteHeader(204)
	case http.MethodPost:
		writeJSON(w, 201, rt)
	default:
		writeJSON(w, 200, rt)
	}
}
