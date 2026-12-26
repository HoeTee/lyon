package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/pluginbus"
	"github.com/king-ly01/lyon-core/internal/seams"
)

type BundleBinding struct {
	Inherited     bool     `json:"inherited,omitempty"`
	Enabled       bool     `json:"enabled"`
	Mode          string   `json:"mode"`
	DisabledTools []string `json:"disabled_tools,omitempty"`
	UpdatedAt     string   `json:"updated_at,omitempty"`
}

func (v BundleBinding) Normalized() BundleBinding {
	if !v.Enabled || (v.Mode != "" && v.Mode != "ATTACHED" && v.Mode != "PINNED_ALWAYS") {
		v.Enabled = false
		v.Mode = "DISABLED"
	} else if v.Mode == "" {
		v.Mode = "ATTACHED"
	}
	return v
}

func ParseBotBundleBindings(profile json.RawMessage) map[string]BundleBinding {
	var p map[string]json.RawMessage
	var bindings map[string]BundleBinding
	if json.Unmarshal(profile, &p) != nil || json.Unmarshal(p["bundles"], &bindings) != nil {
		return nil
	}
	return bindings
}

// BotBundles joins explicit mounts with pre-bundle bindings. Account-wide defaults
// describe availability only. A direct child binding overrides a package mount.
type BotBundles struct {
	Explicit map[string]BundleBinding
	Skills   map[string]seams.BotSkillBinding
	Servers  map[string]seams.BotMCPBinding
}

func LoadBotBundles(ctx context.Context, repo seams.Repository, bot *seams.Bot) (BotBundles, error) {
	b := BotBundles{Explicit: ParseBotBundleBindings(bot.ProfileJSON), Skills: map[string]seams.BotSkillBinding{}, Servers: map[string]seams.BotMCPBinding{}}
	skills, err := repo.ListBotSkillBindings(ctx, bot.UserID, bot.BotID)
	if err != nil {
		return b, err
	}
	servers, err := repo.ListBotMCPBindings(ctx, bot.UserID, bot.BotID)
	if err != nil {
		return b, err
	}
	for _, v := range skills {
		b.Skills[v.SkillID] = v
	}
	for _, v := range servers {
		b.Servers[v.ServerID] = v
	}
	return b, nil
}

func (b BotBundles) Binding(id, pkg string, aliases ...string) BundleBinding {
	kind, raw, _ := strings.Cut(id, ":")
	if v, ok := b.Explicit[id]; ok {
		return v.Normalized()
	}
	if v, ok := b.Explicit[raw]; ok {
		return v.Normalized()
	}
	for _, alias := range aliases {
		if alias == "" {
			continue
		}
		if v, ok := b.Explicit[kind+":"+alias]; ok {
			return v.Normalized()
		}
		if v, ok := b.Explicit[alias]; ok {
			return v.Normalized()
		}
	}
	if v, ok := b.Skills[raw]; kind == "skill" && ok {
		return BundleBinding{Enabled: true, Mode: v.Mode, UpdatedAt: v.UpdatedAt.UTC().Format(time.RFC3339Nano)}.Normalized()
	}
	if v, ok := b.Servers[raw]; kind == "mcp" && ok {
		return BundleBinding{Enabled: v.Enabled, DisabledTools: v.DisabledTools, UpdatedAt: v.UpdatedAt.UTC().Format(time.RFC3339Nano)}.Normalized()
	}
	if pkg != "" {
		parent := b.Binding("pkg:"+pkg, "")
		parent.Inherited = parent.Enabled
		return parent
	}
	return BundleBinding{Mode: "DISABLED"}
}

type bundleSnapshot struct {
	userID, botID string
	BotBundles
	skills     []EffectiveSkill
	servers    []EffectiveMCPServer
	registered map[string]bool
	disabled   map[string]bool
	failed     bool
}
type bundleSnapshotKey struct{}

func (b *Brain) snapshot(ctx context.Context, uid, bid string) *bundleSnapshot {
	if s, _ := ctx.Value(bundleSnapshotKey{}).(*bundleSnapshot); s != nil && s.userID == uid && s.botID == bid {
		return s
	}
	var bot *seams.Bot
	if tc := getToolExecCtx(ctx); tc != nil && tc.bot != nil && tc.bot.BotID == bid {
		bot = tc.bot
	}
	if bot == nil && bid != "" && b.Repo != nil {
		bot, _ = b.Repo.GetBot(ctx, uid, bid)
	}
	return b.newBundleSnapshot(ctx, uid, bid, bot)
}

func (b *Brain) newBundleSnapshot(ctx context.Context, uid, bid string, bot *seams.Bot) *bundleSnapshot {
	s := &bundleSnapshot{userID: uid, botID: bid, disabled: map[string]bool{}, registered: map[string]bool{}}
	if b.Repo == nil {
		return s
	}
	if bid != "" {
		if bot == nil || bot.UserID != uid {
			s.failed = true
			return s
		}
		var err error
		s.BotBundles, err = LoadBotBundles(ctx, b.Repo, bot)
		if err != nil {
			s.failed = true
			return s
		}
		for _, v := range s.Explicit {
			for _, name := range v.DisabledTools {
				s.disabled[name] = true
				switch name {
				case "brain.load_skill", "skill_load":
					s.disabled["brain.load_skill"], s.disabled["skill_load"] = true, true
				case "brain.remember", "memory_save":
					s.disabled["brain.remember"], s.disabled["memory_save"] = true, true
				case "brain.recall_memory", "memory_recall":
					s.disabled["brain.recall_memory"], s.disabled["memory_recall"] = true, true
				case "brain.bot_read_history", "bot_read_history":
					s.disabled["brain.bot_read_history"], s.disabled["bot_read_history"] = true, true
				}
			}
		}
	}
	s.skills = b.snapshotSkills(ctx, s)
	s.servers = b.snapshotServers(ctx, s)
	return s
}

func (s *bundleSnapshot) fixedTools() []seams.ModelToolDef {
	return slices.DeleteFunc(FixedBuiltinToolDefs(), func(t seams.ModelToolDef) bool { return s.disabled[t.Name] })
}

func (s *bundleSnapshot) allowsLegacy(server string) bool {
	return !s.failed && !s.registered[strings.ToLower(server)] && (s.botID == "" || s.Binding("mcp:"+server, "").Enabled)
}

func (s *bundleSnapshot) allowsPlugin(id string, tool *pluginbus.CompiledTool) bool {
	if s.failed {
		return false
	}
	if tool == nil {
		return s.Binding("pkg:"+id, "").Enabled
	}
	name := tool.Contract.Name
	if s.disabled[name] || s.disabled[id+"."+name] || s.disabled["mcp."+id+"."+name] {
		return false
	}
	if tool.Dynamic {
		return s.Binding("pkg:"+id, "").Enabled
	}
	for _, eff := range s.servers {
		if eff.Server.ServerID == tool.ServerID {
			return !eff.DisabledTools[name] && !strings.EqualFold(eff.ToolPermissions[name], "DENY")
		}
	}
	return false
}
