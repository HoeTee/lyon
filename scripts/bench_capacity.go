// Mock LLM stepped-concurrency capacity benchmark driver for lyon-core.
// Pure Go standard library; run via scripts/bench_capacity.sh.
package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type stepResult struct {
	Concurrency   int            `json:"concurrency"`
	Total         int            `json:"total"`
	Passed        int            `json:"passed"`
	Failed        int            `json:"failed"`
	PassRatePct   float64        `json:"pass_rate_pct"`
	WallMS        float64        `json:"wall_ms"`
	ThroughputRPS float64        `json:"throughput_rps"`
	P50MS         float64        `json:"p50_ms"`
	P95MS         float64        `json:"p95_ms"`
	P99MS         float64        `json:"p99_ms"`
	MaxMS         float64        `json:"max_ms"`
	BaselineRSSMB float64        `json:"baseline_rss_mb"`
	PeakRSSMB     float64        `json:"peak_rss_mb"`
	Errors        map[string]int `json:"errors,omitempty"`
}

type benchReport struct {
	BaseURL     string       `json:"base_url"`
	Timestamp   string       `json:"timestamp"`
	Steps       []stepResult `json:"steps"`
	OverallPass float64      `json:"overall_pass_rate_pct"`
}

func main() {
	baseURL := flag.String("base-url", "http://127.0.0.1:8080", "lyon-core public HTTP base URL")
	apiKey := flag.String("api-key", "", "Bearer API key (or LYON_BENCH_API_KEY env)")
	stepsRaw := flag.String("steps", "10,50,100,200", "comma-separated concurrency steps")
	timeout := flag.Duration("timeout", 60*time.Second, "per-request timeout")
	pid := flag.Int("pid", 0, "optional target lyon-core PID for /proc/<pid>/status VmRSS sampling")
	execKind := flag.String("execution-kind", "NONE", "session execution_kind (NONE|LOCAL|CLOUD)")
	minPassRate := flag.Float64("min-pass-rate", 99.0, "minimum overall pass rate percentage for exit 0")
	jsonOut := flag.Bool("json", false, "emit JSON report instead of table")
	flag.Parse()

	key := strings.TrimSpace(*apiKey)
	if key == "" {
		key = strings.TrimSpace(os.Getenv("LYON_BENCH_API_KEY"))
	}
	target := strings.TrimRight(strings.TrimSpace(*baseURL), "/")

	steps, err := parseSteps(*stepsRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid --steps: %v\n", err)
		os.Exit(2)
	}

	client := &http.Client{
		Transport: &http.Transport{
			MaxIdleConns:        512,
			MaxIdleConnsPerHost: 512,
			IdleConnTimeout:     90 * time.Second,
		},
		Timeout: *timeout,
	}

	if err := waitReady(client, target, 15*time.Second); err != nil {
		fmt.Fprintf(os.Stderr, "target not ready (%s): %v\n", target, err)
		os.Exit(1)
	}

	report := benchReport{
		BaseURL:   target,
		Timestamp: time.Now().UTC().Format(time.RFC3339),
		Steps:     make([]stepResult, 0, len(steps)),
	}

	totalAll := 0
	passedAll := 0
	for _, n := range steps {
		res := runStep(client, target, key, *execKind, n, *timeout, *pid)
		report.Steps = append(report.Steps, res)
		totalAll += res.Total
		passedAll += res.Passed
	}
	if totalAll > 0 {
		report.OverallPass = float64(passedAll) * 100.0 / float64(totalAll)
	}

	if *jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(report)
	} else {
		printTable(report, *pid > 0)
	}

	if report.OverallPass < *minPassRate {
		fmt.Fprintf(os.Stderr, "FAIL: overall pass rate %.2f%% < minimum %.2f%%\n", report.OverallPass, *minPassRate)
		os.Exit(1)
	}
}

func parseSteps(raw string) ([]int, error) {
	parts := strings.Split(raw, ",")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("bad step %q", p)
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("at least one concurrency step is required")
	}
	return out, nil
}

func waitReady(client *http.Client, baseURL string, maxWait time.Duration) error {
	deadline := time.Now().Add(maxWait)
	for time.Now().Before(deadline) {
		resp, err := client.Get(baseURL + "/readyz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for %s/readyz", baseURL)
}

func readProcessRSSMB(pid int) float64 {
	if pid <= 0 {
		return 0
	}
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "VmRSS:") {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				kb, err := strconv.ParseFloat(fields[1], 64)
				if err == nil {
					return kb / 1024.0
				}
			}
		}
	}
	return 0
}

func runStep(client *http.Client, baseURL, apiKey, execKind string, n int, timeout time.Duration, pid int) stepResult {
	baselineRSS := readProcessRSSMB(pid)
	var peakRSSBits atomic.Uint64
	peakRSSBits.Store(math.Float64bits(baselineRSS))

	stopSampler := make(chan struct{})
	var samplerWG sync.WaitGroup
	if pid > 0 {
		samplerWG.Add(1)
		go func() {
			defer samplerWG.Done()
			ticker := time.NewTicker(40 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-stopSampler:
					return
				case <-ticker.C:
					cur := readProcessRSSMB(pid)
					for {
						oldBits := peakRSSBits.Load()
						if cur <= math.Float64frombits(oldBits) {
							break
						}
						if peakRSSBits.CompareAndSwap(oldBits, math.Float64bits(cur)) {
							break
						}
					}
				}
			}
		}()
	}

	latencies := make([]float64, 0, n)
	errCounts := make(map[string]int)
	var mu sync.Mutex
	var passed atomic.Int64

	startBarrier := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)

	stepID := time.Now().UnixNano()
	for i := 0; i < n; i++ {
		workerIdx := i
		go func() {
			defer wg.Done()
			<-startBarrier
			t0 := time.Now()
			err := runSingleAgentTurn(client, baseURL, apiKey, execKind, n, workerIdx, stepID, timeout)
			elapsedMS := float64(time.Since(t0).Microseconds()) / 1000.0
			mu.Lock()
			if err != nil {
				errCounts[err.Error()]++
			} else {
				passed.Add(1)
				latencies = append(latencies, elapsedMS)
			}
			mu.Unlock()
		}()
	}

	wallStart := time.Now()
	close(startBarrier)
	wg.Wait()
	wallElapsed := time.Since(wallStart)

	close(stopSampler)
	samplerWG.Wait()
	if cur := readProcessRSSMB(pid); cur > math.Float64frombits(peakRSSBits.Load()) {
		peakRSSBits.Store(math.Float64bits(cur))
	}

	sort.Float64s(latencies)
	passedCount := int(passed.Load())
	failedCount := n - passedCount
	wallSec := wallElapsed.Seconds()
	var rps float64
	if wallSec > 0 {
		rps = float64(passedCount) / wallSec
	}

	res := stepResult{
		Concurrency:   n,
		Total:         n,
		Passed:        passedCount,
		Failed:        failedCount,
		PassRatePct:   float64(passedCount) * 100.0 / float64(n),
		WallMS:        float64(wallElapsed.Microseconds()) / 1000.0,
		ThroughputRPS: rps,
		P50MS:         percentile(latencies, 0.50),
		P95MS:         percentile(latencies, 0.95),
		P99MS:         percentile(latencies, 0.99),
		MaxMS:         percentile(latencies, 1.00),
		BaselineRSSMB: round2(baselineRSS),
		PeakRSSMB:     round2(math.Float64frombits(peakRSSBits.Load())),
	}
	if len(errCounts) > 0 {
		res.Errors = errCounts
	}
	return res
}

func runSingleAgentTurn(client *http.Client, baseURL, apiKey, execKind string, stepN, workerIdx int, stepID int64, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	// 1. Create isolated session/thread
	sessBody, _ := json.Marshal(map[string]any{
		"execution_kind": execKind,
	})
	var sessResp struct {
		SessionID string `json:"session_id"`
		ThreadID  string `json:"thread_id"`
	}
	if err := doJSON(ctx, client, http.MethodPost, baseURL+"/v1/sessions", apiKey, sessBody, http.StatusCreated, &sessResp); err != nil {
		return fmt.Errorf("create_session: %w", err)
	}
	if sessResp.ThreadID == "" {
		return fmt.Errorf("create_session: empty thread_id")
	}

	// 2. Submit Mock LLM turn
	turnBody, _ := json.Marshal(map[string]any{
		"request_id": fmt.Sprintf("bench_%d_%d_%d", stepN, workerIdx, stepID),
		"input":      fmt.Sprintf("capacity benchmark step=%d worker=%d", stepN, workerIdx),
	})
	var turnResp struct {
		TurnID string `json:"turn_id"`
	}
	if err := doJSON(ctx, client, http.MethodPost, baseURL+"/v1/threads/"+sessResp.ThreadID+"/turns", apiKey, turnBody, http.StatusAccepted, &turnResp); err != nil {
		return fmt.Errorf("create_turn: %w", err)
	}

	// 3. Poll thread snapshot until terminal turn status
	pollDelay := 20 * time.Millisecond
	for {
		var snap struct {
			Status string `json:"status"`
			TurnID string `json:"turn_id"`
		}
		if err := doJSON(ctx, client, http.MethodGet, baseURL+"/v1/threads/"+sessResp.ThreadID+"/snapshot", apiKey, nil, http.StatusOK, &snap); err != nil {
			return fmt.Errorf("snapshot: %w", err)
		}
		switch snap.Status {
		case "SUCCEEDED":
			return nil
		case "FAILED", "CANCELLED":
			return fmt.Errorf("turn_status=%s", snap.Status)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("timeout_last_status=%s", snap.Status)
		case <-time.After(pollDelay):
			if pollDelay < 100*time.Millisecond {
				pollDelay += 15 * time.Millisecond
			}
		}
	}
}

func doJSON(ctx context.Context, client *http.Client, method, url, apiKey string, body []byte, wantStatus int, out any) error {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, r)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != wantStatus {
		return fmt.Errorf("http_%d", resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("decode_json")
		}
	}
	return nil
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	if p >= 1.0 {
		return round2(sorted[len(sorted)-1])
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return round2(sorted[idx])
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func printTable(r benchReport, hasRSS bool) {
	fmt.Printf("Lyon Mock LLM Capacity Benchmark (%s)\n", r.Timestamp)
	fmt.Printf("Target: %s\n\n", r.BaseURL)
	if hasRSS {
		fmt.Printf("| Concurrency | Pass Rate | Passed/Total | Wall (ms) | RPS | p50 (ms) | p95 (ms) | p99 (ms) | Peak RSS (MiB) |\n")
		fmt.Printf("| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, s := range r.Steps {
			fmt.Printf("| %d | %.2f%% | %d/%d | %.1f | %.1f | %.1f | %.1f | %.1f | %.2f |\n",
				s.Concurrency, s.PassRatePct, s.Passed, s.Total, s.WallMS, s.ThroughputRPS, s.P50MS, s.P95MS, s.P99MS, s.PeakRSSMB)
		}
	} else {
		fmt.Printf("| Concurrency | Pass Rate | Passed/Total | Wall (ms) | RPS | p50 (ms) | p95 (ms) | p99 (ms) | Peak RSS |\n")
		fmt.Printf("| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
		for _, s := range r.Steps {
			fmt.Printf("| %d | %.2f%% | %d/%d | %.1f | %.1f | %.1f | %.1f | %.1f | N/A |\n",
				s.Concurrency, s.PassRatePct, s.Passed, s.Total, s.WallMS, s.ThroughputRPS, s.P50MS, s.P95MS, s.P99MS)
		}
	}
	fmt.Printf("\nOverall Pass Rate: %.2f%%\n", r.OverallPass)
	for _, s := range r.Steps {
		if len(s.Errors) > 0 {
			fmt.Printf("Step %d errors: %v\n", s.Concurrency, s.Errors)
		}
	}
}
