package codemode_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/codemode"
	"github.com/king-ly01/lyon-core/internal/seams"
)

// TestHelperCodemodeWorker is re-executed as an isolated subprocess by Supervisor tests.
func TestHelperCodemodeWorker(t *testing.T) {
	if os.Getenv("LYON_CODEMODE_TEST_WORKER") != "1" {
		return
	}
	err := codemode.RunWorker(context.Background(), os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintf(os.Stderr, "worker error: %v\n", err)
		os.Exit(1)
	}
	os.Exit(0)
}

func testWorkerCmd(_ context.Context) *exec.Cmd {
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperCodemodeWorker$")
	cmd.Env = append(os.Environ(), "LYON_CODEMODE_TEST_WORKER=1", "GOMEMLIMIT=16MiB")
	return cmd
}

type memJournal struct {
	mu      sync.Mutex
	entries map[string]codemode.JournalEntry
}

func newMemJournal() *memJournal {
	return &memJournal{entries: make(map[string]codemode.JournalEntry)}
}

func journalKey(parentStepID string, callSeq int) string {
	return fmt.Sprintf("%s:%d", parentStepID, callSeq)
}

func (j *memJournal) LookupJournal(_ context.Context, parentStepID string, callSeq int) (*codemode.JournalEntry, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	e, ok := j.entries[journalKey(parentStepID, callSeq)]
	if !ok {
		return nil, nil
	}
	cp := e
	return &cp, nil
}

func (j *memJournal) SaveJournal(_ context.Context, entry codemode.JournalEntry) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries[journalKey(entry.ParentStepID, entry.CallSeq)] = entry
	return nil
}

func TestCodemodeDeterministicReplayAcrossCrash(t *testing.T) {
	journal := newMemJournal()
	sup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: 4,
		CPULimit:   5 * time.Second,
		WorkerCmd:  testWorkerCmd,
	})

	// 5-step script accumulating local JS variables across tool calls.
	script := `
		let sum = 0;
		let tags = [];
		for (let i = 1; i <= 5; i++) {
			const res = tools.call("step_op", { step: i });
			sum += res.value;
			tags.push(res.tag);
		}
		return { sum: sum, tags: tags, count: tags.length };
	`

	var execCounts [6]atomic.Int32

	// Run #1: simulate pod crash / kill right when step 3 starts (after steps 1 & 2 committed to Journal).
	ctx1, cancel1 := context.WithCancel(context.Background())
	defer cancel1()

	_, err := sup.Run(ctx1, "st_cm_replay_1", script, journal, func(ctx context.Context, childStepID string, callSeq int, toolName string, args json.RawMessage) (json.RawMessage, error) {
		if callSeq == 3 {
			// Simulate abrupt Brain pod death before step 3 executes.
			cancel1()
			return nil, context.Canceled
		}
		execCounts[callSeq].Add(1)
		return json.Marshal(map[string]any{
			"value": callSeq * 10,
			"tag":   fmt.Sprintf("v%d", callSeq),
		})
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run 1 expected context.Canceled, got %v", err)
	}
	if execCounts[1].Load() != 1 || execCounts[2].Load() != 1 || execCounts[3].Load() != 0 {
		t.Fatalf("unexpected run 1 counts: [1]=%d [2]=%d [3]=%d",
			execCounts[1].Load(), execCounts[2].Load(), execCounts[3].Load())
	}

	// Run #2: brand new worker subprocess! Steps 1 & 2 MUST replay from Journal with ZERO re-execution.
	rawResult, err := sup.Run(context.Background(), "st_cm_replay_1", script, journal, func(ctx context.Context, childStepID string, callSeq int, toolName string, args json.RawMessage) (json.RawMessage, error) {
		if callSeq <= 2 {
			t.Errorf("step %d MUST NOT re-execute on replay!", callSeq)
		}
		execCounts[callSeq].Add(1)
		return json.Marshal(map[string]any{
			"value": callSeq * 10,
			"tag":   fmt.Sprintf("v%d", callSeq),
		})
	})
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}

	// Verify exact 1 execution per step across both runs.
	for i := 1; i <= 5; i++ {
		if got := execCounts[i].Load(); got != 1 {
			t.Fatalf("step %d executed %d times across crash+replay, want 1", i, got)
		}
	}

	var parsed struct {
		Sum   int      `json:"sum"`
		Tags  []string `json:"tags"`
		Count int      `json:"count"`
	}
	if err := json.Unmarshal(rawResult, &parsed); err != nil {
		t.Fatalf("unmarshal result %s: %v", string(rawResult), err)
	}
	// 10 + 20 + 30 + 40 + 50 = 150
	if parsed.Sum != 150 || parsed.Count != 5 || len(parsed.Tags) != 5 || parsed.Tags[0] != "v1" || parsed.Tags[4] != "v5" {
		t.Fatalf("unexpected replayed JS state: %+v", parsed)
	}
}

func TestCodemodeNondeterministicReplayDetected(t *testing.T) {
	journal := newMemJournal()
	// Pre-populate journal step 1 with args {"x":1}
	_ = journal.SaveJournal(context.Background(), codemode.JournalEntry{
		ParentStepID: "st_cm_mismatch",
		CallSeq:      1,
		ChildStepID:  codemode.ChildStepID("st_cm_mismatch", 1),
		ToolName:     "op",
		ArgsDigest:   codemode.CanonicalArgsDigest(json.RawMessage(`{"x":1}`)),
		Status:       "COMPLETED",
		ResultJSON:   json.RawMessage(`{"ok":true}`),
	})

	sup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: 2,
		CPULimit:   3 * time.Second,
		WorkerCmd:  testWorkerCmd,
	})

	// Script calls step 1 with DIFFERENT args {"x":2}
	_, err := sup.Run(context.Background(), "st_cm_mismatch", `return tools.call("op", { x: 2 });`, journal, func(context.Context, string, int, string, json.RawMessage) (json.RawMessage, error) {
		t.Fatalf("tool caller should not be invoked on digest mismatch")
		return nil, nil
	})
	if !errors.Is(err, codemode.ErrNondeterministicReplay) {
		t.Fatalf("expected ErrNondeterministicReplay, got %v", err)
	}
}

func TestCodemodeInfiniteLoopSIGKILLTimeout(t *testing.T) {
	sup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: 2,
		CPULimit:   500 * time.Millisecond,
		WorkerCmd:  testWorkerCmd,
	})

	start := time.Now()
	_, err := sup.Run(context.Background(), "st_cm_loop", `while (true) {}`, nil, func(context.Context, string, int, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	})
	elapsed := time.Since(start)

	if !errors.Is(err, codemode.ErrCPUTimeout) {
		t.Fatalf("expected ErrCPUTimeout, got %v", err)
	}
	if elapsed > 2500*time.Millisecond {
		t.Fatalf("CPU timeout took too long: %v", elapsed)
	}
}

func TestCodemodeCPUTimerPausesDuringToolIO(t *testing.T) {
	// CPU limit is 400ms, but 3 tool calls sleep 250ms each (750ms total I/O).
	// Because CPU timer pauses during ToolCaller execution, this must succeed!
	sup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: 2,
		CPULimit:   400 * time.Millisecond,
		WorkerCmd:  testWorkerCmd,
	})

	script := `
		let total = 0;
		for (let i = 0; i < 3; i++) {
			const r = tools.call("slow_io", { i: i });
			total += r.n;
		}
		return { total: total };
	`

	raw, err := sup.Run(context.Background(), "st_cm_pause_timer", script, nil, func(ctx context.Context, _ string, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
		time.Sleep(250 * time.Millisecond)
		return json.RawMessage(`{"n":1}`), nil
	})
	if err != nil {
		t.Fatalf("expected success with paused CPU timer during tool I/O, got %v", err)
	}
	var out struct {
		Total int `json:"total"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || out.Total != 3 {
		t.Fatalf("unexpected output: %s (err=%v)", string(raw), err)
	}
}

func TestCodemodeErrParkedOnStep2(t *testing.T) {
	journal := newMemJournal()
	sup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: 2,
		CPULimit:   5 * time.Second,
		WorkerCmd:  testWorkerCmd,
	})

	script := `
		const a = tools.call("fs_read", { path: "a.txt" });
		const b = tools.call("exec", { command: "rm -rf build" });
		return { a: a.ok, b: b.ok };
	`

	var step1Calls atomic.Int32
	_, err := sup.Run(context.Background(), "st_cm_park", script, journal, func(ctx context.Context, _ string, callSeq int, _ string, _ json.RawMessage) (json.RawMessage, error) {
		if callSeq == 1 {
			step1Calls.Add(1)
			return json.RawMessage(`{"ok":true}`), nil
		}
		if callSeq == 2 {
			return nil, seams.ErrParked
		}
		return json.RawMessage(`{}`), nil
	})
	if !errors.Is(err, seams.ErrParked) {
		t.Fatalf("expected seams.ErrParked, got %v", err)
	}
	if step1Calls.Load() != 1 {
		t.Fatalf("expected step 1 to run once, got %d", step1Calls.Load())
	}

	// Resume after user approval: step 1 replays from journal, step 2 now succeeds.
	raw, err := sup.Run(context.Background(), "st_cm_park", script, journal, func(ctx context.Context, _ string, callSeq int, _ string, _ json.RawMessage) (json.RawMessage, error) {
		if callSeq == 1 {
			t.Errorf("step 1 should replay from journal on resume")
		}
		return json.RawMessage(`{"ok":true}`), nil
	})
	if err != nil {
		t.Fatalf("resume failed: %v", err)
	}
	if string(raw) != `{"a":true,"b":true}` {
		t.Fatalf("unexpected resume output: %s", string(raw))
	}
}

func TestCodemodeNondeterministicGlobalsBlocked(t *testing.T) {
	sup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: 2,
		CPULimit:   3 * time.Second,
		WorkerCmd:  testWorkerCmd,
	})

	// 1. Verify typeof checks show globals are unavailable.
	raw, err := sup.Run(context.Background(), "st_cm_globals_check", `
		return {
			dateType: typeof Date,
			mathRandomType: typeof Math.random,
			setTimeoutType: typeof setTimeout,
			setIntervalType: typeof setInterval,
			fetchType: typeof fetch,
			requireType: typeof require
		};
	`, nil, func(context.Context, string, int, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	})
	if err != nil {
		t.Fatalf("globals typeof check failed: %v", err)
	}
	var types map[string]string
	if err := json.Unmarshal(raw, &types); err != nil {
		t.Fatalf("unmarshal types: %v", err)
	}
	for k, v := range types {
		if v != "undefined" {
			t.Errorf("expected %s == undefined, got %q", k, v)
		}
	}

	// 2. Calling new Date() fails with JS exception.
	_, err = sup.Run(context.Background(), "st_cm_date_call", `return new Date().getTime();`, nil, func(context.Context, string, int, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	})
	if !errors.Is(err, codemode.ErrJSException) {
		t.Fatalf("expected ErrJSException for new Date(), got %v", err)
	}

	// 3. Calling Math.random() fails with JS exception.
	_, err = sup.Run(context.Background(), "st_cm_rand_call", `return Math.random();`, nil, func(context.Context, string, int, string, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	})
	if !errors.Is(err, codemode.ErrJSException) {
		t.Fatalf("expected ErrJSException for Math.random(), got %v", err)
	}
}

func TestCodemodeConcurrencySemaphore(t *testing.T) {
	const maxWorkers = 4
	const totalJobs = 8

	sup := codemode.NewSupervisor(codemode.SupervisorConfig{
		MaxWorkers: maxWorkers,
		CPULimit:   5 * time.Second,
		WorkerCmd:  testWorkerCmd,
	})

	var active atomic.Int32
	var maxObserved atomic.Int32
	var wg sync.WaitGroup
	errCh := make(chan error, totalJobs)

	for i := 0; i < totalJobs; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, err := sup.Run(
				context.Background(),
				fmt.Sprintf("st_cm_conc_%d", idx),
				`return tools.call("hold", {});`,
				nil,
				func(ctx context.Context, _ string, _ int, _ string, _ json.RawMessage) (json.RawMessage, error) {
					cur := active.Add(1)
					for {
						prev := maxObserved.Load()
						if cur <= prev || maxObserved.CompareAndSwap(prev, cur) {
							break
						}
					}
					time.Sleep(150 * time.Millisecond)
					active.Add(-1)
					return json.RawMessage(`{"ok":true}`), nil
				},
			)
			if err != nil {
				errCh <- err
			}
		}(i)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent worker failed: %v", err)
	}

	peak := maxObserved.Load()
	if peak > maxWorkers {
		t.Fatalf("semaphore violated: maxObserved=%d > maxWorkers=%d", peak, maxWorkers)
	}
	if peak < 2 {
		t.Fatalf("expected concurrent execution across semaphore slots, got maxObserved=%d", peak)
	}
}
