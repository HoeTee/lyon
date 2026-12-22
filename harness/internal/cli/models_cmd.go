package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"
)

func cmdModels(ctx context.Context, client *Client, cfg Config, gf globalFlags, args []string, out io.Writer) error {
	const rootUsage = `Usage:
  lyonbruv models [list] [--json]
  lyonbruv models connect --name <name> --base-url <url> [--api-key <key>] [--model m1,m2] [--global] [--json]
  lyonbruv models default <model_id>
  lyonbruv models rm <model_id>`

	if len(args) > 0 && isHelpArg(args[0]) {
		_, _ = fmt.Fprintln(out, rootUsage)
		return nil
	}

	if len(args) == 0 || args[0] == "list" || strings.HasPrefix(args[0], "-") {
		rest := args
		if len(args) > 0 && args[0] == "list" {
			rest = args[1:]
		}
		fs := newFlagSet("models list")
		if help, err := parseSubFlags(fs, rest, nil, &gf, "Usage: lyonbruv models [list] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		models, err := client.ListModels(ctx)
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, models)
		}
		if len(models) == 0 {
			_, _ = fmt.Fprintln(out, "No models registered. Run 'lyonbruv models connect' or '/connect' inside TUI.")
			return nil
		}
		for _, m := range models {
			star := " "
			if m.IsDefault {
				star = "★"
			}
			prov := cmp.Or(m.ProviderName, m.Provider, "openai")
			scope := cmp.Or(m.Scope, m.Source, "env")
			cw := m.ContextWindow
			if cw <= 0 {
				cw = 128000
			}
			hint := ""
			if m.KeyHint != "" {
				hint = " · key=" + m.KeyHint
			}
			_, _ = fmt.Fprintf(out, "%s %-34s  [%s · %s · %dk%s]\n", star, m.ID, prov, scope, cw/1000, hint)
		}
		return nil
	}

	switch args[0] {
	case "connect", "add":
		fs := newFlagSet("models connect")
		name := fs.String("name", "", "Provider name (e.g. deepseek, my-gateway)")
		preset := fs.String("preset", "custom", "Preset ID (openai|deepseek|openrouter|gemini|siliconflow|ollama|custom)")
		baseURL := fs.String("base-url", "", "OpenAI-compatible Base URL")
		apiKey := fs.String("api-key", "", "Upstream API Key (encrypted on server, never stored locally)")
		apiType := fs.String("api-type", "chat", "API type: chat|responses")
		modelList := fs.String("model", "", "Comma-separated model IDs (optional if upstream supports /v1/models)")
		globalScope := fs.Bool("global", false, "Register as GLOBAL team-shared provider (admin only)")
		ctxWin := fs.Int("context", 128000, "Context window tokens")
		skipProbe := fs.Bool("skip-probe", false, "Skip connectivity test")
		if help, err := parseSubFlags(fs, args[1:], map[string]bool{"global": true, "skip-probe": true}, &gf,
			"Usage: lyonbruv models connect --name <name> --base-url <url> [--api-key <key>] [--model m1,m2] [--global] [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if strings.TrimSpace(*name) == "" || strings.TrimSpace(*baseURL) == "" {
			return fmt.Errorf("usage: lyonbruv models connect --name <name> --base-url <url> [--api-key <key>] [--model m1,m2] [--global]")
		}
		var ids []string
		for _, s := range strings.Split(*modelList, ",") {
			if t := strings.TrimSpace(s); t != "" {
				ids = append(ids, t)
			}
		}
		if !*skipProbe {
			testModel := ""
			if len(ids) > 0 {
				testModel = ids[0]
			}
			pr, err := client.ProbeProvider(ctx, *baseURL, *apiKey, *apiType, testModel)
			if err != nil {
				return fmt.Errorf("probe failed: %w", err)
			}
			if !pr.OK {
				return fmt.Errorf("connectivity test failed (%dms): %s", pr.LatencyMs, pr.Error)
			}
			_, _ = fmt.Fprintf(out, "Probe OK (%dms via %s, discovered %d models)\n", pr.LatencyMs, pr.Method, len(pr.DiscoveredModels))
			if len(ids) == 0 {
				limit := min(len(pr.DiscoveredModels), 10)
				ids = pr.DiscoveredModels[:limit]
			}
		}
		if len(ids) == 0 {
			return fmt.Errorf("no models discovered; pass --model <id1,id2>")
		}
		scope := "USER"
		if *globalScope {
			scope = "GLOBAL"
		}
		prov, saved, err := client.UpsertProvider(ctx, UpsertProviderReq{
			Name:            *name,
			Preset:          *preset,
			Scope:           scope,
			BaseURL:         *baseURL,
			APIType:         *apiType,
			APIKey:          *apiKey,
			ModelIDs:        ids,
			SetDefaultModel: ids[0],
			ContextWindow:   *ctxWin,
		})
		if err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, map[string]any{"provider": prov, "models": saved})
		}
		_, _ = fmt.Fprintf(out, "Connected provider %s (%s · %s · key=%s) with %d model(s):\n", prov.Name, prov.Scope, prov.BaseURL, prov.KeyHint, len(saved))
		for _, m := range saved {
			_, _ = fmt.Fprintf(out, "  - %s\n", m.ID)
		}
		return nil

	case "default":
		fs := newFlagSet("models default")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv models default <model_id> [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: lyonbruv models default <model_id>")
		}
		target := fs.Arg(0)
		if err := client.SetDefaultModel(ctx, target); err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, map[string]any{"default_model": target})
		}
		_, _ = fmt.Fprintf(out, "Default model set to %s\n", target)
		return nil

	case "rm", "delete":
		fs := newFlagSet("models rm")
		if help, err := parseSubFlags(fs, args[1:], nil, &gf, "Usage: lyonbruv models rm <model_id> [--json]", out); help || err != nil {
			return err
		}
		if err := requireAuthHint(cfg); err != nil {
			return err
		}
		if fs.NArg() < 1 {
			return fmt.Errorf("usage: lyonbruv models rm <model_id>")
		}
		target := fs.Arg(0)
		if err := client.DeleteModel(ctx, target); err != nil {
			return err
		}
		if gf.jsonOut {
			return writeJSON(out, map[string]any{"removed": target})
		}
		_, _ = fmt.Fprintf(out, "Removed model %s\n", target)
		return nil

	default:
		return fmt.Errorf("usage: lyonbruv models [list | connect | default <id> | rm <id>]")
	}
}
