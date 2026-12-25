package bootstrap

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/king-ly01/lyon-core/internal/codemode"
	"github.com/king-ly01/lyon-core/internal/core"
	"github.com/king-ly01/lyon-core/internal/gateway"
	"github.com/king-ly01/lyon-core/internal/pluginbus"
	rediscache "github.com/king-ly01/lyon-core/internal/plugins/cache/redis"
	"github.com/king-ly01/lyon-core/internal/plugins/exechost/tunnel"
	"github.com/king-ly01/lyon-core/internal/plugins/llm/openai"
	"github.com/king-ly01/lyon-core/internal/plugins/websearch"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// startBrain boots the stateless Brain worker runtime.
// IRON RULE: Brain NEVER reads LLM_API_KEY or WEB_SEARCH_API_KEY!
func startBrain(
	ctx context.Context,
	internalTok string,
	cp *gateway.ControlPlane,
	repo seams.Repository,
	cache rediscache.CacheExt,
	artifacts seams.ArtifactStore,
	logger *slog.Logger,
) (*core.Brain, error) {
	internalURL := envOr("CONTROL_INTERNAL_URL", "http://127.0.0.1:8081")
	if cp != nil {
		internalURL = "http://" + cp.InternalAIAddr()
	}
	modelClient := openai.NewGatewayClient(internalURL, internalTok)
	webClient := websearch.NewGatewayClient(internalURL, internalTok)

	var execHost seams.ExecHost
	if cp != nil {
		execHost = cp.Hub
	} else {
		execHost = tunnel.NewHub(tunnel.Config{
			SelfRelayAddr: "brain-client",
			InternalToken: internalTok,
			Cache:         cache,
		})
	}

	maxCMWorkers := envInt("MAX_CODEMODE_WORKERS", 4)
	maxConcurrentRuns := envInt("BRAIN_MAX_CONCURRENT_RUNS", 40)
	cmSup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: maxCMWorkers,
		CPULimit:   5 * time.Second,
	})
	policyEng := core.NewPolicyEngine(repo, nil)
	nodeID := envOr("POD_NAME", fmt.Sprintf("brain-%d", os.Getpid()))

	var pluginReg *pluginbus.Registry
	if cp != nil {
		pluginReg = cp.PluginRegistry
	}

	brain := core.NewBrain(core.BrainConfig{
		NodeID:            nodeID,
		PollInterval:      250 * time.Millisecond,
		MaxConcurrentRuns: maxConcurrentRuns,
		InternalAIBaseURL: internalURL,
		InternalAIToken:   internalTok,
	}, core.BrainDeps{
		Repo:           repo,
		Cache:          cache,
		Model:          modelClient,
		WebSearch:      webClient,
		ExecHost:       execHost,
		Policy:         policyEng,
		Artifacts:      artifacts,
		Codemode:       cmSup,
		Audit:          repo,
		Logger:         logger,
		PluginRegistry: pluginReg,
	})
	if cp != nil && cp.Public != nil {
		brain.CloudWaker = cp.WakeCloudForTool
	}
	if err := brain.Start(ctx); err != nil {
		return nil, err
	}
	logger.Info("brain started", "node_id", nodeID, "internal_gateway", internalURL, "max_codemode_workers", maxCMWorkers, "max_concurrent_runs", maxConcurrentRuns)
	return brain, nil
}
