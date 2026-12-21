package codemode

import (
	"context"
	"strings"
	"testing"
)

func TestDefaultWorkerCmdCleanEnvIsolation(t *testing.T) {
	t.Setenv("PG_WORKER_DSN", "postgres://brain_worker:topsecret@pg:5432/lyon")
	t.Setenv("MINIO_ROOT_PASSWORD", "supersecretminio")
	t.Setenv("INTERNAL_AI_TOKEN", "internal-secret-999")
	t.Setenv("GOMEMLIMIT", "2GiB")
	t.Setenv("GOGC", "200")

	cmd := defaultWorkerCmd(context.Background())

	var sawMemLimit, sawGOGC bool
	for _, kv := range cmd.Env {
		for _, forbidden := range []string{"PG_WORKER_DSN=", "MINIO_ROOT_PASSWORD=", "INTERNAL_AI_TOKEN="} {
			if strings.HasPrefix(kv, forbidden) {
				t.Fatalf("codemode-worker leaked secret env var: %q", kv)
			}
		}
		if kv == "GOMEMLIMIT=16MiB" {
			sawMemLimit = true
		}
		if kv == "GOGC=50" {
			sawGOGC = true
		}
		if strings.HasPrefix(kv, "GOMEMLIMIT=") && kv != "GOMEMLIMIT=16MiB" {
			t.Fatalf("unexpected GOMEMLIMIT override: %q", kv)
		}
	}
	if !sawMemLimit || !sawGOGC {
		t.Fatalf("expected GOMEMLIMIT=16MiB and GOGC=50 in worker env, got %v", cmd.Env)
	}

	// enforceWorkerEnvLimits must also override any larger GOMEMLIMIT passed by custom WorkerCmd.
	enforced := enforceWorkerEnvLimits([]string{"LYON_TEST=1", "GOMEMLIMIT=512MiB"})
	found16 := false
	for _, kv := range enforced {
		if strings.HasPrefix(kv, "GOMEMLIMIT=") {
			if kv != "GOMEMLIMIT=16MiB" {
				t.Fatalf("expected GOMEMLIMIT=16MiB, got %q", kv)
			}
			found16 = true
		}
	}
	if !found16 {
		t.Fatalf("expected GOMEMLIMIT=16MiB in enforced env: %v", enforced)
	}
}
