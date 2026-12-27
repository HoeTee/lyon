package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func botLabel(bt seams.Bot) string {
	profile := ParseBotProfile(bt.ProfileJSON)
	if name := strings.TrimSpace(profile.DisplayName); name != "" {
		return name
	}
	if name := strings.TrimSpace(profile.Name); name != "" {
		return name
	}
	return bt.Slug
}

func invalidPeer(ref string) bool {
	return ref == "" || strings.HasPrefix(ref, "@") || ref == "*" || strings.EqualFold(ref, "everyone") || strings.EqualFold(ref, "all") || strings.EqualFold(ref, "broadcast")
}

// Spawn only compares slugs. A display name or an ID must never claim a new slug.
func (b *Brain) resolveBot(ctx context.Context, req *middleware.ToolReq, ref string, slugOnly bool) (*seams.Bot, error) {
	ref = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(ref), "@"))
	if invalidPeer(ref) {
		return nil, fmt.Errorf("invalid bot reference")
	}
	bots, err := b.Repo.ListBotsByUser(ctx, req.UserID, true)
	if err != nil {
		return nil, err
	}
	// Picker identities are scoped to this turn. A stale or conflicting pick
	// must never silently resolve to a different bot with the same slug.
	selected := ""
	if tc := getToolExecCtx(ctx); !slugOnly && tc != nil && tc.turn != nil && len(tc.turn.OptionsJSON) != 0 {
		var opts struct {
			Mentions []struct {
				BotID string `json:"bot_id"`
				Slug  string `json:"slug"`
			} `json:"mentions"`
		}
		if err := json.Unmarshal(tc.turn.OptionsJSON, &opts); err != nil {
			return nil, fmt.Errorf("invalid mention options")
		}
		for _, m := range opts.Mentions {
			if !strings.EqualFold(m.Slug, ref) {
				continue
			}
			if m.BotID == "" || selected != "" && selected != m.BotID {
				return nil, fmt.Errorf("ambiguous bot mention; use a bot ID")
			}
			selected = m.BotID
		}
	}
	var match *seams.Bot
	best, count := 0, 0
	for i := range bots {
		bt := &bots[i]
		if bt.UserID != req.UserID {
			continue
		}
		rank := 0
		switch {
		case selected != "":
			if bt.BotID != selected || !strings.EqualFold(bt.Slug, ref) {
				continue
			}
			rank = 4
		case !slugOnly && bt.BotID == ref:
			rank = 4
		case strings.EqualFold(bt.Slug, ref):
			rank = 2
			if slugOnly && bt.SessionID == req.SessionID {
				rank = 3
			}
		case !slugOnly && (strings.EqualFold(botLabel(*bt), ref) || strings.EqualFold(strings.TrimSpace(ParseBotProfile(bt.ProfileJSON).Name), ref)):
			rank = 1
		}
		if rank > best {
			best, match, count = rank, bt, 1
		} else if rank == best {
			count++
		}
	}
	if match == nil {
		return nil, seams.ErrNotFound
	}
	if count > 1 {
		return nil, fmt.Errorf("ambiguous bot reference; use a bot ID")
	}
	if match.LifecycleStatus != "ACTIVE" || match.ThreadID == "" {
		return nil, fmt.Errorf("bot unavailable")
	}
	if !slugOnly && (match.ThreadID == req.ThreadID || match.BotID == getToolExecCtx(ctx).botID()) {
		return nil, fmt.Errorf("cannot target self")
	}
	return match, nil
}

func (b *Brain) execBotDispatch(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	type spawnBotSpec struct {
		Slug            string `json:"slug"`
		Instructions    string `json:"instructions"`
		RolePrompt      string `json:"role_prompt"`
		Task            string `json:"task"`
		Message         string `json:"message"`
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoning_effort"`
	}
	var a struct {
		Action          string         `json:"action"`
		TargetSlug      string         `json:"target_slug"`
		Instructions    string         `json:"instructions"`
		ReasoningEffort string         `json:"reasoning_effort"`
		Message         string         `json:"message"`
		Task            string         `json:"task"`
		RolePrompt      string         `json:"role_prompt"`
		Model           string         `json:"model"`
		TimeoutSec      int            `json:"timeout_sec"`
		Bots            []spawnBotSpec `json:"bots"`
	}
	_ = json.Unmarshal(req.ArgsJSON, &a)
	action := strings.ToLower(strings.TrimSpace(a.Action))

	// Hard guard: bots may NEVER delete or remove peer persistent bots (Invariant I6).
	if action == "delete" || action == "remove" {
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "POLICY_DENIED",
			Output:    "POLICY_DENIED: deleting persistent bots is restricted to HUMAN_ORIGIN",
		}, nil
	}

	switch action {
	case "list":
		bots, err := b.Repo.ListBotsByUser(ctx, req.UserID, true)
		if err != nil {
			return nil, err
		}
		type botInfo struct {
			DisplayName     string `json:"display_name"`
			BotID           string `json:"bot_id"`
			Slug            string `json:"slug"`
			ThreadID        string `json:"thread_id"`
			IsPrimary       bool   `json:"is_primary"`
			LifecycleStatus string `json:"lifecycle_status"`
		}
		out := make([]botInfo, 0, len(bots))
		for _, bt := range bots {
			if bt.LifecycleStatus != "ACTIVE" {
				continue
			}
			out = append(out, botInfo{
				DisplayName:     botLabel(bt),
				BotID:           bt.BotID,
				Slug:            bt.Slug,
				ThreadID:        bt.ThreadID,
				IsPrimary:       bt.IsPrimary,
				LifecycleStatus: bt.LifecycleStatus,
			})
		}
		data, _ := json.Marshal(out)
		return &middleware.ToolResp{Output: string(data), Data: data}, nil

	case "progress":
		// Cold-read bots.progress_json directly from PG (ZERO workspace wake!).
		if a.TargetSlug != "" {
			bt, err := b.resolveBot(ctx, req, a.TargetSlug, false)
			if err != nil {
				return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_NOT_FOUND", Output: err.Error()}, nil
			}
			data, _ := json.Marshal(map[string]any{
				"slug":     bt.Slug,
				"bot_id":   bt.BotID,
				"progress": bt.ProgressJSON,
			})
			return &middleware.ToolResp{Output: string(data), Data: data}, nil
		}
		bots, err := b.Repo.ListBotsByUser(ctx, req.UserID, true)
		if err != nil {
			return nil, err
		}
		all := make([]map[string]any, 0, len(bots))
		for _, bt := range bots {
			if bt.LifecycleStatus != "ACTIVE" {
				continue
			}
			all = append(all, map[string]any{
				"slug":     bt.Slug,
				"bot_id":   bt.BotID,
				"progress": bt.ProgressJSON,
			})
		}
		data, _ := json.Marshal(all)
		return &middleware.ToolResp{Output: string(data), Data: data}, nil

	case "spawn":
		specs := a.Bots
		if len(specs) == 0 && strings.TrimSpace(a.TargetSlug) != "" {
			specs = []spawnBotSpec{{
				Slug:            a.TargetSlug,
				Instructions:    a.Instructions,
				RolePrompt:      a.RolePrompt,
				Task:            a.Task,
				Message:         a.Message,
				Model:           a.Model,
				ReasoningEffort: a.ReasoningEffort,
			}}
		}
		if len(specs) == 0 {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: bots array or target_slug is required for spawn"}, nil
		}
		tc := getToolExecCtx(ctx)
		nextHop := 1
		if tc != nil {
			nextHop = tc.hopCount + 1
		}
		if nextHop > maxBotMessageHopCount {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "HOP_LIMIT_EXCEEDED",
				Output:    fmt.Sprintf("HOP_LIMIT_EXCEEDED: max hop_count (%d) exceeded", maxBotMessageHopCount),
			}, nil
		}

		activeCount, err := b.Repo.CountActiveBots(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}

		type spawnedItem struct {
			BotID      string `json:"bot_id"`
			Slug       string `json:"slug"`
			ThreadID   string `json:"thread_id"`
			Created    bool   `json:"created"`
			Dispatched bool   `json:"dispatched"`
		}
		results := make([]spawnedItem, 0, len(specs))
		dispatchedAny := false

		for idx, sp := range specs {
			slug := strings.TrimPrefix(strings.TrimSpace(sp.Slug), "@")
			if invalidPeer(slug) {
				return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: fmt.Sprintf("INVALID_ARGS: invalid slug at index %d", idx)}, nil
			}
			var target *seams.Bot
			created := false
			if existing, gErr := b.resolveBot(ctx, req, slug, true); gErr == nil && existing != nil {
				target = existing
			} else if !errors.Is(gErr, seams.ErrNotFound) {
				return invalidBrainArgs(gErr.Error())
			} else {
				if activeCount >= maxActiveBotsPerSession {
					return &middleware.ToolResp{
						IsError:   true,
						ErrorCode: "QUOTA_EXCEEDED",
						Output:    fmt.Sprintf("QUOTA_EXCEEDED: max_active_bots (%d) reached", maxActiveBotsPerSession),
					}, nil
				}
				instr := strings.TrimSpace(sp.Instructions)
				if instr == "" {
					instr = strings.TrimSpace(sp.RolePrompt)
				}
				prof := map[string]any{}
				var parentBot *seams.Bot
				if tc != nil {
					parentBot = tc.bot
				}
				if resolvedModel := b.resolvePeerBotModel(ctx, req.UserID, sp.Model, parentBot); resolvedModel != "" {
					prof["model"] = resolvedModel
				}
				if sp.ReasoningEffort != "" {
					prof["reasoning_effort"] = sp.ReasoningEffort
				}
				if instr != "" {
					prof["instructions"] = instr
					prof["role_prompt"] = instr
				}
				profJSON, _ := json.Marshal(prof)
				now := time.Now().UTC()
				botID := "bot_" + uuid.NewString()[:12]
				threadID := "th_" + uuid.NewString()[:12]
				newBot := seams.Bot{
					BotID:           botID,
					UserID:          req.UserID,
					SessionID:       req.SessionID,
					ThreadID:        threadID,
					MainThreadID:    threadID,
					Slug:            slug,
					IsPrimary:       false,
					LifecycleStatus: "ACTIVE",
					ProfileJSON:     profJSON,
					ProgressJSON:    json.RawMessage(`{"status":"IDLE"}`),
					CreatedAt:       now,
				}
				newThread := seams.Thread{
					ThreadID:        threadID,
					UserID:          req.UserID,
					SessionID:       req.SessionID,
					AgentName:       slug,
					Kind:            "BOT_MAIN",
					LifecycleStatus: "ACTIVE",
					OwnerBotID:      botID,
					CreatedAt:       now,
				}
				if err := b.Repo.CreateBot(ctx, newBot, newThread); err != nil {
					return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_CREATE_FAILED", Output: err.Error()}, nil
				}
				activeCount++
				created = true
				target = &newBot

				evPayload, _ := json.Marshal(map[string]any{
					"bot_id":     newBot.BotID,
					"thread_id":  newBot.ThreadID,
					"slug":       newBot.Slug,
					"session_id": newBot.SessionID,
				})
				_, _ = b.Repo.AppendSessionFeed(ctx, req.UserID, req.SessionID, "bot.created", evPayload)
				_, _ = b.Repo.AppendUserFeed(ctx, req.UserID, "bot.created", evPayload)
				b.publishWake(ctx, seams.WakeFeedChannel(req.UserID))
			}

			taskText := strings.TrimSpace(sp.Task)
			if taskText == "" {
				taskText = strings.TrimSpace(sp.Message)
			}
			dispatched := false
			if taskText != "" {
				reqID := fmt.Sprintf("botspawn:%s:%d", req.StepID, idx)
				if err := b.deliverTask(ctx, req, target, reqID, taskText, nextHop, a.TimeoutSec); err != nil {
					return peerSendError(err)
				}
				dispatched = true
				dispatchedAny = true
			}

			results = append(results, spawnedItem{
				BotID:      target.BotID,
				Slug:       target.Slug,
				ThreadID:   target.ThreadID,
				Created:    created,
				Dispatched: dispatched,
			})
		}
		if dispatchedAny {
			b.triggerPoll()
		}
		data, _ := json.Marshal(map[string]any{"bots": results})
		return &middleware.ToolResp{Output: string(data), Data: data}, nil

	case "create":
		slug := strings.TrimSpace(a.TargetSlug)
		if invalidPeer(strings.TrimSpace(strings.TrimPrefix(slug, "@"))) {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: valid target_slug is required"}, nil
		}
		activeCount, err := b.Repo.CountActiveBots(ctx, req.SessionID)
		if err != nil {
			return nil, err
		}
		if activeCount >= maxActiveBotsPerSession {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "QUOTA_EXCEEDED",
				Output:    fmt.Sprintf("QUOTA_EXCEEDED: max_active_bots (%d) reached", maxActiveBotsPerSession),
			}, nil
		}
		if a.Instructions == "" {
			a.Instructions = a.RolePrompt
		}
		return b.parkProposal(ctx, req, "BOT_CREATE_PROPOSAL", "Create persistent Bot: "+slug, map[string]any{"slug": slug, "instructions": a.Instructions, "model": a.Model, "reasoning_effort": a.ReasoningEffort})

	case "send":
		slug := strings.TrimSpace(a.TargetSlug)
		if invalidPeer(strings.TrimSpace(strings.TrimPrefix(slug, "@"))) {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BROADCAST_FORBIDDEN", Output: "BROADCAST_FORBIDDEN: @everyone broadcast is forbidden"}, nil
		}
		if strings.TrimSpace(a.Message) == "" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: message is required for send"}, nil
		}
		target, err := b.resolveBot(ctx, req, slug, false)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_NOT_FOUND", Output: err.Error()}, nil
		}

		tc := getToolExecCtx(ctx)
		nextHop := 1
		if tc != nil {
			nextHop = tc.hopCount + 1
		}
		if nextHop > maxBotMessageHopCount {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "HOP_LIMIT_EXCEEDED",
				Output:    fmt.Sprintf("HOP_LIMIT_EXCEEDED: max hop_count (%d) exceeded", maxBotMessageHopCount),
			}, nil
		}

		reqID := "botmsg:" + req.StepID
		if err := b.deliverTask(ctx, req, target, reqID, a.Message, nextHop, a.TimeoutSec); err != nil {
			return peerSendError(err)
		}
		b.triggerPoll()
		out, _ := json.Marshal(map[string]any{
			"delivered":  true,
			"target":     target.Slug,
			"thread_id":  target.ThreadID,
			"hop_count":  nextHop,
			"request_id": "botmsg:" + req.StepID,
		})
		return &middleware.ToolResp{Output: string(out), Data: out}, nil

	default:
		return &middleware.ToolResp{
			IsError:   true,
			ErrorCode: "INVALID_ARGS",
			Output:    fmt.Sprintf("INVALID_ARGS: unsupported bot_dispatch action %q", a.Action),
		}, nil
	}
}

func botIsPrimaryOrNil(bot *seams.Bot) bool {
	return bot == nil || bot.IsPrimary
}

// matchAvailableModel checks whether requestedModel matches one of the models
// registered for userID. knownCatalog is true only when ListModels returned at
// least one model, so minimal test mocks returning empty lists are unaffected.
func (b *Brain) matchAvailableModel(ctx context.Context, userID, requestedModel string) (canonical string, matched bool, knownCatalog bool) {
	want := strings.TrimSpace(requestedModel)
	if want == "" || b.Model == nil {
		return "", false, false
	}
	models, err := b.Model.ListModels(ctx, userID)
	if err != nil || len(models) == 0 {
		return "", false, false
	}
	for _, m := range models {
		if m.ID == want {
			return m.ID, true, true
		}
	}
	for _, m := range models {
		if strings.EqualFold(m.ID, want) {
			return m.ID, true, true
		}
	}
	return "", false, true
}

// resolveDefaultModel resolves an empty or "default" model name to the user's
// preferred active/connected model from the catalog before calling an unconfigured fallback.
func (b *Brain) resolveDefaultModel(ctx context.Context, userID string) string {
	if b.Model == nil {
		return ""
	}
	models, err := b.Model.ListModels(ctx, userID)
	if err != nil || len(models) == 0 {
		return ""
	}
	for _, m := range models {
		if m.IsDefault && strings.EqualFold(m.Source, "db") && strings.TrimSpace(m.ID) != "" {
			return m.ID
		}
	}
	for _, m := range models {
		if m.IsDefault && strings.TrimSpace(m.ID) != "" {
			return m.ID
		}
	}
	for _, m := range models {
		if strings.EqualFold(m.Source, "db") && strings.TrimSpace(m.ID) != "" {
			return m.ID
		}
	}
	for _, m := range models {
		if id := strings.TrimSpace(m.ID); id != "" && !strings.EqualFold(id, "default") {
			return id
		}
	}
	return ""
}

// resolvePeerBotModel validates an LLM-supplied peer bot model against the user's
// configured models. If the LLM leaves it blank or hallucinates an unavailable model
// (e.g. "gpt-5.1-codex"), it inherits the parent bot's valid model or falls back to
// "" (user's active default model).
func (b *Brain) resolvePeerBotModel(ctx context.Context, userID, requested string, parentBot *seams.Bot) string {
	req := strings.TrimSpace(requested)
	if req != "" && !strings.EqualFold(req, "default") {
		if canonical, ok, known := b.matchAvailableModel(ctx, userID, req); ok {
			return canonical
		} else if !known {
			return req
		}
	}
	if parentBot != nil {
		parentModel := strings.TrimSpace(ParseBotProfile(parentBot.ProfileJSON).Model)
		if parentModel != "" && !strings.EqualFold(parentModel, "default") {
			if canonical, ok, known := b.matchAvailableModel(ctx, userID, parentModel); ok {
				return canonical
			} else if !known {
				return parentModel
			}
		}
	}
	return ""
}
