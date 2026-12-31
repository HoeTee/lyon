package core

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestBrainFailedTurnRedactsModelError(t *testing.T) {
	e := setupTestEnv(t, "CLOUD", nil)
	e.brain.cfg.RetryBaseBackoff = time.Millisecond
	e.model.SetFallback(func(context.Context, seams.ModelReq, func(seams.ModelChunk) error) (*seams.ModelResp, error) {
		return nil, errors.New("upstream Authorization: Bearer test-canary")
	})
	runV43(t, e, "hello")
	payload := string(waitV43Event(t, e, "turn.failed").Payload)
	if strings.Contains(payload, "test-canary") || !strings.Contains(payload, "upstream Authorization: Bearer [REDACTED]") {
		t.Fatal("persisted turn.failed did not redact the model error while preserving context")
	}
}
