package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
)

func (b *Brain) listAccountBots(ctx context.Context, userID, sessionID string) ([]seams.Bot, error) {
	bots, err := b.Repo.ListBotsByUser(ctx, userID, true)
	if err == nil && len(bots) > 0 {
		active := make([]seams.Bot, 0, len(bots))
		for _, bt := range bots {
			if bt.LifecycleStatus == "ACTIVE" || bt.LifecycleStatus == "" {
				active = append(active, bt)
			}
		}
		if len(active) > 0 {
			return active, nil
		}
	}
	return b.Repo.ListBots(ctx, userID, sessionID)
}

func (b *Brain) findAccountBotBySlug(ctx context.Context, userID, sessionID, ref string) (*seams.Bot, error) {
	slug := strings.TrimPrefix(strings.TrimSpace(ref), "@")
	if slug == "" {
		return nil, seams.ErrNotFound
	}
	if bt, err := b.Repo.GetBotBySlug(ctx, userID, sessionID, slug); err == nil && bt != nil && bt.LifecycleStatus == "ACTIVE" {
		return bt, nil
	}
	bots, err := b.Repo.ListBotsByUser(ctx, userID, true)
	if err != nil {
		return nil, err
	}
	var match *seams.Bot
	for i := range bots {
		bt := bots[i]
		if bt.LifecycleStatus != "ACTIVE" && bt.LifecycleStatus != "" {
			continue
		}
		if strings.EqualFold(bt.Slug, slug) || bt.BotID == slug {
			cp := bt
			match = &cp
		}
	}
	if match != nil {
		return match, nil
	}
	return nil, seams.ErrNotFound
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
		bots, err := b.listAccountBots(ctx, req.UserID, req.SessionID)
		if err != nil {
			return nil, err
		}
		type botInfo struct {
			BotID           string `json:"bot_id"`
			Slug            string `json:"slug"`
			ThreadID        string `json:"thread_id"`
			IsPrimary       bool   `json:"is_primary"`
			LifecycleStatus string `json:"lifecycle_status"`
		}
		out := make([]botInfo, 0, len(bots))
		for _, bt := range bots {
			out = append(out, botInfo{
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
			bt, err := b.findAccountBotBySlug(ctx, req.UserID, req.SessionID, a.TargetSlug)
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
		bots, err := b.listAccountBots(ctx, req.UserID, req.SessionID)
		if err != nil {
			return nil, err
		}
		all := make([]map[string]any, 0, len(bots))
		for _, bt := range bots {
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
		senderSlug := "main"
		senderID := req.ThreadID
		senderBotID := ""
		if tc != nil {
			nextHop = tc.hopCount + 1
			if tc.bot != nil {
				senderSlug = tc.bot.Slug
				senderID = tc.bot.BotID
				senderBotID = tc.bot.BotID
			}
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
			if slug == "" || strings.EqualFold(slug, "everyone") || slug == "*" {
				return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: fmt.Sprintf("INVALID_ARGS: invalid slug at index %d", idx)}, nil
			}
			var target *seams.Bot
			created := false
			if existing, gErr := b.findAccountBotBySlug(ctx, req.UserID, req.SessionID, slug); gErr == nil && existing != nil {
				target = existing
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
			}

			taskText := strings.TrimSpace(sp.Task)
			if taskText == "" {
				taskText = strings.TrimSpace(sp.Message)
			}
			dispatched := false
			if taskText != "" {
				reqID := fmt.Sprintf("botspawn:%s:%d", req.StepID, idx)
				b.recordBotDispatch(ctx, req.UserID, senderBotID, req.TurnID, target.BotID, reqID, a.TimeoutSec)
				wrapped := WrapProvenance("bot:"+senderSlug, "bot_message", "INFORMATION_ONLY", taskText)
				msgPayload, _ := json.Marshal(map[string]any{
					"content":        wrapped,
					"from_slug":      senderSlug,
					"from_thread_id": req.ThreadID,
					"hop_count":      nextHop,
				})
				if err := b.Repo.DeliverCrossBotMessage(ctx, req.ThreadID, target.ThreadID, seams.ControlInboxItem{
					UserID:     req.UserID,
					ThreadID:   target.ThreadID,
					RequestID:  reqID,
					Kind:       "BOT_MESSAGE",
					SenderKind: "BOT",
					SenderID:   senderID,
					HopCount:   nextHop,
					Payload:    msgPayload,
					Status:     "PENDING",
					CreatedAt:  time.Now().UTC(),
				}); err != nil {
					return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_SEND_FAILED", Output: err.Error()}, nil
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
		if slug == "" || strings.EqualFold(slug, "@everyone") || slug == "*" {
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
		if slug == "" || strings.EqualFold(slug, "@everyone") || slug == "*" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BROADCAST_FORBIDDEN", Output: "BROADCAST_FORBIDDEN: @everyone broadcast is forbidden"}, nil
		}
		if strings.TrimSpace(a.Message) == "" {
			return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: "INVALID_ARGS: message is required for send"}, nil
		}
		target, err := b.findAccountBotBySlug(ctx, req.UserID, req.SessionID, slug)
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_NOT_FOUND", Output: err.Error()}, nil
		}

		tc := getToolExecCtx(ctx)
		nextHop := 1
		senderSlug := "bot"
		senderID := req.ThreadID
		senderBotID := ""
		if tc != nil {
			nextHop = tc.hopCount + 1
			if tc.bot != nil {
				senderSlug = tc.bot.Slug
				senderID = tc.bot.BotID
				senderBotID = tc.bot.BotID
			}
		}
		if nextHop > maxBotMessageHopCount {
			return &middleware.ToolResp{
				IsError:   true,
				ErrorCode: "HOP_LIMIT_EXCEEDED",
				Output:    fmt.Sprintf("HOP_LIMIT_EXCEEDED: max hop_count (%d) exceeded", maxBotMessageHopCount),
			}, nil
		}

		reqID := "botmsg:" + req.StepID
		b.recordBotDispatch(ctx, req.UserID, senderBotID, req.TurnID, target.BotID, reqID, a.TimeoutSec)

		// Wrap body with anti-spoof provenance envelope (Invariant I10).
		wrapped := WrapProvenance("bot:"+senderSlug, "bot_message", "INFORMATION_ONLY", a.Message)
		msgPayload, _ := json.Marshal(map[string]any{
			"content":        wrapped,
			"from_slug":      senderSlug,
			"from_thread_id": req.ThreadID,
			"hop_count":      nextHop,
		})
		err = b.Repo.DeliverCrossBotMessage(ctx, req.ThreadID, target.ThreadID, seams.ControlInboxItem{
			UserID:     req.UserID,
			ThreadID:   target.ThreadID,
			RequestID:  reqID,
			Kind:       "BOT_MESSAGE",
			SenderKind: "BOT",
			SenderID:   senderID,
			HopCount:   nextHop,
			Payload:    msgPayload,
			Status:     "PENDING",
			CreatedAt:  time.Now().UTC(),
		})
		if err != nil {
			return &middleware.ToolResp{IsError: true, ErrorCode: "BOT_SEND_FAILED", Output: err.Error()}, nil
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
