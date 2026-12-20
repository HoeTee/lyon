package core

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/king-ly01/lyon-core/internal/middleware"
	"github.com/king-ly01/lyon-core/internal/seams"
	"github.com/king-ly01/lyon-core/pkg/redact"
)

func (tc *toolExecCtx) botID() string {
	if tc != nil {
		if tc.bot != nil {
			return tc.bot.BotID
		}
		if tc.thread != nil {
			return tc.thread.OwnerBotID
		}
	}
	return ""
}

func (b *Brain) parkProposal(ctx context.Context, req *middleware.ToolReq, kind, title string, fields map[string]any) (*middleware.ToolResp, error) {
	tc := getToolExecCtx(ctx)
	id := "int_" + uuid.NewString()
	fields["interaction_id"], fields["turn_id"], fields["step_id"] = id, req.TurnID, req.StepID
	payload, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	step, err := b.Repo.GetToolStep(ctx, req.StepID)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	meta := parkedStepMeta{InteractionID: id, Kind: kind, ToolName: req.ToolName, ArgsDigest: step.ArgsDigest, ArgsJSON: req.ArgsJSON}
	if tc != nil {
		meta.ToolCallID = tc.toolCallID
	}
	step.Status, step.UpdatedAt = "WAITING_APPROVAL", now
	step.ResultJSON, _ = json.Marshal(meta)
	if err = b.Repo.UpdateToolStep(ctx, req.LeaseGuard, *step); err != nil {
		return nil, err
	}
	if err = b.Repo.CreateInteraction(ctx, req.LeaseGuard, seams.Interaction{InteractionID: id, UserID: req.UserID, ThreadID: req.ThreadID, TurnID: req.TurnID, StepID: req.StepID, Kind: kind, PromptJSON: payload, Status: "PENDING", CreatedAt: now}); err != nil {
		return nil, err
	}
	item, err := b.Repo.OpenUserInboxItem(ctx, seams.UserInboxItem{ItemID: "inb_" + uuid.NewString(), UserID: req.UserID, SessionID: req.SessionID, ThreadID: req.ThreadID, BotID: tc.botID(), Kind: kind, Priority: 80, DedupKey: kind + ":" + req.StepID, Title: title, PayloadJSON: payload, Status: "OPEN", CreatedAt: now})
	if err != nil {
		return nil, err
	}
	feed, _ := json.Marshal(map[string]string{"item_id": item.ItemID, "kind": kind, "interaction_id": id, "thread_id": req.ThreadID})
	_, _ = b.Repo.AppendSessionFeed(ctx, req.UserID, req.SessionID, "inbox.opened", feed)
	_, _ = b.Repo.AppendUserFeed(ctx, req.UserID, "inbox.opened", feed)
	return nil, seams.ErrParked
}

func brainTools() []dynamicToolEntry {
	return []dynamicToolEntry{
		{"brain.bot_read_history", "brain", "Read recent bot conversation history", json.RawMessage(`{"type":"object","properties":{"target_slug":{"type":"string"},"bot_id":{"type":"string"},"thread_id":{"type":"string"},"limit":{"type":"integer"}}}`)},
		{"brain.remember", "brain", "Save a user memory", json.RawMessage(`{"type":"object","properties":{"key":{"type":"string"},"content":{"type":"string"},"scope":{"enum":["USER","BOT"]}},"required":["key","content"]}`)},
		{"brain.recall_memory", "brain", "Search user memories", json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"},"scope":{"enum":["USER","BOT"]},"limit":{"type":"integer"}}}`)},
		{"brain.load_skill", "brain", "Load an enabled skill by name", json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"skill_id":{"type":"string"}}}`)},
		{"brain.schedule", "brain", "Propose a scheduled routine for human confirmation", json.RawMessage(`{"type":"object","properties":{"cron_expr":{"type":"string"},"prompt":{"type":"string"},"timezone":{"type":"string"},"execution_hint":{"enum":["CLOUD","LOCAL","AUTO"]}},"required":["cron_expr","prompt"]}`)},
	}
}

func brainResult(v any, err error) (*middleware.ToolResp, error) {
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &middleware.ToolResp{Output: string(data), Data: data}, nil
}
func invalidBrainArgs(msg string) (*middleware.ToolResp, error) {
	return &middleware.ToolResp{IsError: true, ErrorCode: "INVALID_ARGS", Output: msg}, nil
}

func (b *Brain) execBrainTool(ctx context.Context, req *middleware.ToolReq) (*middleware.ToolResp, error) {
	var a struct {
		Key, Content, Query, Scope, Name, Prompt, Timezone string
		Limit                                              int
		Slug                                               string `json:"target_slug"`
		BotID                                              string `json:"bot_id"`
		ThreadID                                           string `json:"thread_id"`
		SkillID                                            string `json:"skill_id"`
		Cron                                               string `json:"cron_expr"`
		Hint                                               string `json:"execution_hint"`
	}
	if json.Unmarshal(req.ArgsJSON, &a) != nil {
		return invalidBrainArgs("expected JSON object")
	}
	if a.Limit <= 0 || a.Limit > 100 {
		a.Limit = 20
	}
	uid := req.UserID
	botID := getToolExecCtx(ctx).botID()
	switch req.ToolName {
	case "brain.remember", "brain.recall_memory":
		scope := strings.ToUpper(cmp.Or(a.Scope, "USER"))
		if scope == "USER" {
			botID = ""
		} else if scope != "BOT" || botID == "" {
			return invalidBrainArgs("invalid memory scope")
		}
		if req.ToolName == "brain.recall_memory" {
			return brainResult(b.Repo.ListUserMemories(ctx, uid, scope, botID, a.Query, a.Limit))
		}
		if strings.TrimSpace(a.Key) == "" || strings.TrimSpace(a.Content) == "" {
			return invalidBrainArgs("key and content required")
		}
		return brainResult(b.Repo.UpsertUserMemory(ctx, seams.UserMemory{UserID: uid, Scope: scope, BotID: botID, Key: a.Key, Content: a.Content}))
	case "brain.schedule":
		zone, hint := cmp.Or(a.Timezone, "Asia/Shanghai"), strings.ToUpper(cmp.Or(a.Hint, "CLOUD"))
		if botID == "" || strings.TrimSpace(a.Prompt) == "" || (hint != "AUTO" && hint != "CLOUD" && hint != "LOCAL") {
			return invalidBrainArgs("bot, prompt and valid execution_hint required")
		}
		if _, err := nextFire(a.Cron, zone, time.Now()); err != nil {
			return invalidBrainArgs(err.Error())
		}
		return b.parkProposal(ctx, req, "ROUTINE_CREATE_PROPOSAL", "Create routine: "+a.Cron, map[string]any{"bot_id": botID, "cron_expr": a.Cron, "timezone": zone, "prompt": a.Prompt, "execution_hint": hint})
	case "brain.load_skill":
		skills, err := b.Repo.ListSkills(ctx, uid)
		if err != nil {
			return nil, err
		}
		for _, sk := range skills {
			if !sk.Enabled || (sk.OwnerUserID != "" && sk.OwnerUserID != uid) || !(a.SkillID != "" && sk.SkillID == a.SkillID || a.SkillID == "" && a.Name != "" && sk.Name == a.Name) {
				continue
			}
			content := sk.Summary
			if reader, ok := b.Artifacts.(interface {
				GetObject(context.Context, string, string) ([]byte, error)
			}); ok && sk.ArtifactURI != "" {
				raw, err := reader.GetObject(ctx, uid, sk.ArtifactURI)
				if err != nil {
					return nil, err
				}
				content = string(raw)
			}
			return brainResult(map[string]any{"skill": sk, "content": content}, nil)
		}
		return nil, seams.ErrNotFound
	case "brain.bot_read_history":
		tid := cmp.Or(a.ThreadID, req.ThreadID)
		if a.BotID != "" || a.Slug != "" {
			var bot *seams.Bot
			var err error
			if a.BotID != "" {
				bot, err = b.Repo.GetBot(ctx, uid, a.BotID)
			} else {
				bot, err = b.Repo.GetBotBySlug(ctx, uid, req.SessionID, a.Slug)
			}
			if err != nil {
				return nil, err
			}
			tid = bot.ThreadID
		}
		th, err := b.Repo.GetThread(ctx, tid)
		if err != nil {
			return nil, err
		}
		if th.UserID != uid {
			return nil, seams.ErrForbidden
		}
		var messages []seams.ChatMessage
		err = b.walkEvents(ctx, tid, func(ev seams.ThreadEvent) {
			if ev.Kind != "user_message" && ev.Kind != "assistant_message" && ev.Kind != "bot_message" {
				return
			}
			if msg, ok := eventToChatMessage(ev); ok && msg.Content != "" {
				messages = append(messages, seams.ChatMessage{Role: msg.Role, Content: redact.Text(msg.Content)})
				if len(messages) > a.Limit {
					messages = messages[1:]
				}
			}
		})
		return brainResult(messages, err)
	}
	return nil, seams.ErrNotFound
}
