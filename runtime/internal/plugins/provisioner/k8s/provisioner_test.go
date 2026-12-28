package k8s

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

func TestWorkspaceEgressProxyEnv(t *testing.T) {
	p, err := New(Config{APIServer: "https://k8s.local", BearerToken: "test", ExtraEnv: map[string]string{"http_proxy": "http://override"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, proxy := range []string{"", "http://user@egress:9092", "socks5://egress", "https:///", "http://egress:9092", "https://egress"} {
		t.Setenv("WORKSPACE_EGRESS_PROXY_URL", proxy)
		want := map[string]string{}
		if proxy == "http://egress:9092" || proxy == "https://egress" {
			want = map[string]string{"HTTP_PROXY": proxy, "HTTPS_PROXY": proxy, "NO_PROXY": "127.0.0.1,localhost,.svc,.cluster.local,172.18.0.2"}
		}
		for _, v := range p.BuildPodManifest(seams.WorkspaceSpec{}).Spec.Containers[0].Env {
			if strings.HasSuffix(strings.ToUpper(v.Name), "_PROXY") {
				if value, ok := want[v.Name]; !ok || value != v.Value {
					t.Errorf("unexpected %s", v.Name)
				}
				delete(want, v.Name)
			}
		}
		if len(want) != 0 {
			t.Error("missing proxy configuration")
		}
	}
}

func TestBuildPodManifestCompliance(t *testing.T) {
	t.Setenv("WORKSPACE_DESKTOP_ENABLED", "false")
	t.Setenv("WORKSPACE_DESKTOP_MAX_DISPLAYS", "1")
	t.Setenv("WORKSPACE_DESKTOP_LIMIT", "6")
	prov, err := New(Config{
		APIServer:         "https://k8s.local",
		Namespace:         "lyon-core",
		BearerToken:       "sa-tok",
		DefaultTunnelAddr: "control-plane.lyon-core.svc:9090",
		ExtraEnv: map[string]string{
			"WORKSPACE_DESKTOP_ENABLED":      "true",
			"WORKSPACE_DESKTOP_MAX_DISPLAYS": "5",
			"CUSTOM_OK":                      "1",
			"GOMODCACHE":                     "/bad/override",
			"PLAYWRIGHT_BROWSERS_PATH":       "/bad/override",
			"XDG_CACHE_HOME":                 "/bad/override",
		},
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	if prov.Kind() != "k8s-pod" {
		t.Fatalf("expected kind k8s-pod, got %s", prov.Kind())
	}

	pod := prov.BuildPodManifest(seams.WorkspaceSpec{
		WorkspaceID:  "ws_Alpha_01",
		UserID:       "u1",
		SessionID:    "s1",
		ImageProfile: "browser",
		TunnelAddr:   "cp.lyon-core.svc:9090",
		PairToken:    "pair_xyz",
	})

	// 1. Assert /dev/shm 512Mi Memory emptyDir volume & mount
	var foundShmVol, foundCPUVol bool
	for _, v := range pod.Spec.Volumes {
		if v.Name == "dshm" && v.EmptyDir != nil && v.EmptyDir.Medium == "Memory" && v.EmptyDir.SizeLimit == "512Mi" {
			foundShmVol = true
		}
		if v.Name == "cpu-online" && v.HostPath != nil && v.HostPath.Path == "/sys/devices/system/cpu/online" {
			foundCPUVol = true
		}
	}
	if !foundShmVol {
		t.Fatalf("missing /dev/shm emptyDir Memory 512Mi volume: %+v", pod.Spec.Volumes)
	}
	if !foundCPUVol {
		t.Fatalf("missing /sys/devices/system/cpu/online hostPath volume: %+v", pod.Spec.Volumes)
	}

	// 2. Assert main container env vars, dual-UID layout, mounts, and NO forbidden env overrides
	if len(pod.Spec.Containers) != 2 {
		t.Fatalf("expected 2 containers (workspace + dind), got %d", len(pod.Spec.Containers))
	}
	mainC := pod.Spec.Containers[0]
	envMap := make(map[string]string)
	for _, e := range mainC.Env {
		envMap[e.Name] = e.Value
	}
	for k, want := range map[string]string{
		"WORKSPACE_DESKTOP_ENABLED":      "false",
		"WORKSPACE_DESKTOP_MAX_DISPLAYS": "1",
		"WORKSPACE_ID":                   "ws_Alpha_01",
		"TUNNEL_ADDR":                    "cp.lyon-core.svc:9090",
		"PAIR_TOKEN":                     "pair_xyz",
		"MODE":                           "CLOUD",
		"DOCKER_HOST":                    "unix:///var/run/dind/docker.sock",
		"LYON_DAEMON_UID":                "10001",
		"LYON_WORKSPACE_UID":             "10002",
		"CUSTOM_OK":                      "1",
	} {
		if envMap[k] != want {
			t.Errorf("env %s = %q, want %q", k, envMap[k], want)
		}
	}
	for _, forbidden := range []string{"GOMODCACHE", "PLAYWRIGHT_BROWSERS_PATH", "XDG_CACHE_HOME"} {
		if _, exists := envMap[forbidden]; exists {
			t.Fatalf("forbidden env override %q MUST NOT be set", forbidden)
		}
	}
	if mainC.SecurityContext == nil || mainC.SecurityContext.RunAsUser == nil || *mainC.SecurityContext.RunAsUser != 10001 {
		t.Fatalf("expected dual-UID RunAsUser=10001, got %+v", mainC.SecurityContext)
	}
	var foundShmMount, foundCPUMountRO, foundDinDMount bool
	for _, vm := range mainC.VolumeMounts {
		if vm.MountPath == "/dev/shm" {
			foundShmMount = true
		}
		if vm.MountPath == "/sys/devices/system/cpu/online" && vm.ReadOnly {
			foundCPUMountRO = true
		}
		if vm.MountPath == "/var/run/dind" {
			foundDinDMount = true
		}
	}
	if !foundShmMount || !foundCPUMountRO || !foundDinDMount {
		t.Fatalf("missing required mounts on workspace container: shm=%v cpuRO=%v dind=%v", foundShmMount, foundCPUMountRO, foundDinDMount)
	}

	// 3. Assert default workspace resource requests (100m / 128Mi) and limits (2 / 2Gi)
	if mainC.Resources == nil ||
		mainC.Resources.Requests["cpu"] != "100m" || mainC.Resources.Requests["memory"] != "128Mi" ||
		mainC.Resources.Limits["cpu"] != "2" || mainC.Resources.Limits["memory"] != "2Gi" {
		t.Fatalf("unexpected default workspace resources: %+v", mainC.Resources)
	}

	// 4. Assert docker:27-dind-rootless sidecar with seccompProfile: Unconfined & /var/run/dind
	dindC := pod.Spec.Containers[1]
	if dindC.Image != "docker:27-dind-rootless" {
		t.Fatalf("expected docker:27-dind-rootless sidecar, got %s", dindC.Image)
	}
	if dindC.SecurityContext == nil || dindC.SecurityContext.SeccompProfile == nil || dindC.SecurityContext.SeccompProfile.Type != "Unconfined" {
		t.Fatalf("expected seccompProfile Unconfined on dind sidecar, got %+v", dindC.SecurityContext)
	}
}

func TestBuildPodManifestCustomResources(t *testing.T) {
	prov, err := New(Config{
		APIServer:     "https://k8s.local",
		BearerToken:   "sa-tok",
		CPURequest:    "150m",
		MemoryRequest: "256Mi",
		CPULimit:      "4",
		MemoryLimit:   "4Gi",
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	pod := prov.BuildPodManifest(seams.WorkspaceSpec{WorkspaceID: "ws_res"})
	res := pod.Spec.Containers[0].Resources
	if res == nil ||
		res.Requests["cpu"] != "150m" || res.Requests["memory"] != "256Mi" ||
		res.Limits["cpu"] != "4" || res.Limits["memory"] != "4Gi" {
		t.Fatalf("expected custom resource overrides, got %+v", res)
	}
}

func TestK8sProvisionerLifecycleHTTP(t *testing.T) {
	var mu sync.Mutex
	pods := make(map[string]PodManifest)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-sa-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method {
		case http.MethodGet:
			name := r.URL.Path[len("/api/v1/namespaces/lyon-core/pods/"):]
			pod, ok := pods[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(pod)
		case http.MethodPost:
			var pod PodManifest
			if err := json.NewDecoder(r.Body).Decode(&pod); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			pod.Status = &PodStatus{Phase: "Running", PodIP: "10.42.0.9"}
			pods[pod.Metadata.Name] = pod
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(pod)
		case http.MethodDelete:
			name := r.URL.Path[len("/api/v1/namespaces/lyon-core/pods/"):]
			if _, ok := pods[name]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(pods, name)
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	prov, err := New(Config{
		APIServer:   srv.URL,
		Namespace:   "lyon-core",
		BearerToken: "test-sa-token",
		HTTPClient:  srv.Client(),
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}

	ctx := context.Background()
	ep1, err := prov.EnsureRunning(ctx, seams.WorkspaceSpec{WorkspaceID: "ws-42", UserID: "u1", SessionID: "s1", PairToken: "pt"})
	if err != nil || ep1.InstanceRef != "lyon-core/lyon-ws-ws-42" {
		t.Fatalf("EnsureRunning create failed: ep=%+v err=%v", ep1, err)
	}

	// Second call sees existing Running pod
	ep2, err := prov.EnsureRunning(ctx, seams.WorkspaceSpec{WorkspaceID: "ws-42", UserID: "u1", SessionID: "s1"})
	if err != nil || ep2.Status != "RUNNING" {
		t.Fatalf("EnsureRunning existing failed: ep=%+v err=%v", ep2, err)
	}

	// Hibernate removes pod
	if err := prov.Hibernate(ctx, "ws-42"); err != nil {
		t.Fatalf("Hibernate failed: %v", err)
	}
	// Destroy on already-deleted pod is idempotent
	if err := prov.Destroy(ctx, "ws-42"); err != nil {
		t.Fatalf("Destroy idempotent failed: %v", err)
	}
}

func TestProvisioner_PVCWorkspacePersistence(t *testing.T) {
	var createdPVC bool
	var createdPod PodManifest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pods/lyon-ws-ws-pvc"):
			w.WriteHeader(http.StatusNotFound)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/persistentvolumeclaims"):
			createdPVC = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"kind":"PersistentVolumeClaim"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/pods"):
			_ = json.NewDecoder(r.Body).Decode(&createdPod)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"kind":"Pod"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	prov, err := New(Config{
		APIServer:       srv.URL,
		Namespace:       "lyon-core",
		BearerToken:     "tok",
		HTTPClient:      srv.Client(),
		EnablePVC:       true,
		PVCStorageClass: "local-path",
		PVCSize:         "5Gi",
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := prov.EnsureRunning(context.Background(), seams.WorkspaceSpec{WorkspaceID: "ws-pvc", UserID: "u1", SessionID: "s1", PairToken: "pt"}); err != nil {
		t.Fatalf("EnsureRunning PVC: %v", err)
	}
	if !createdPVC {
		t.Fatal("expected PVC to be created before Pod")
	}
	foundPVCVol := false
	foundShm512 := false
	for _, v := range createdPod.Spec.Volumes {
		if v.Name == "workspace-data" && v.PersistentVolumeClaim != nil && v.PersistentVolumeClaim.ClaimName == "lyon-pvc-ws-pvc" {
			foundPVCVol = true
		}
		if v.Name == "dshm" && v.EmptyDir != nil && v.EmptyDir.Medium == "Memory" && v.EmptyDir.SizeLimit == "512Mi" {
			foundShm512 = true
		}
	}
	if !foundPVCVol || !foundShm512 || createdPod.Spec.SecurityContext == nil || createdPod.Spec.SecurityContext.FSGroup == nil || *createdPod.Spec.SecurityContext.FSGroup != 10001 {
		t.Fatalf("expected workspace-data PVC mount, 512Mi dshm, and fsGroup=10001, got %+v", createdPod.Spec)
	}
	var hasWorkspaceSubPath, hasStateSubPath bool
	for _, vm := range createdPod.Spec.Containers[0].VolumeMounts {
		if vm.Name == "workspace-data" && vm.MountPath == "/workspace" && vm.SubPath == "workspace" {
			hasWorkspaceSubPath = true
		}
		if vm.Name == "workspace-data" && vm.MountPath == "/var/lib/ws-daemon" && vm.SubPath == "state" {
			hasStateSubPath = true
		}
	}
	if !hasWorkspaceSubPath || !hasStateSubPath {
		t.Fatalf("expected PVC subPath mounts for both /workspace (workspace) and /var/lib/ws-daemon (state), got %+v", createdPod.Spec.Containers[0].VolumeMounts)
	}
	if len(createdPod.Spec.InitContainers) != 1 || createdPod.Spec.InitContainers[0].Name != "init-workspace-dirs" {
		t.Fatalf("expected init-workspace-dirs initContainer to ensure PVC dir ownership, got %+v", createdPod.Spec.InitContainers)
	}
	initArgs := strings.Join(createdPod.Spec.InitContainers[0].Args, " ")
	if !strings.Contains(initArgs, "10002:10001") || !strings.Contains(initArgs, "2775") || !strings.Contains(initArgs, "10001:10001") || !strings.Contains(initArgs, "0755") {
		t.Fatalf("unexpected init-workspace-dirs permissions script: %s", initArgs)
	}
}

func TestProvisioner_SATokenRotationTTLAnd401Retry(t *testing.T) {
	tokenFile := t.TempDir() + "/token"
	if err := os.WriteFile(tokenFile, []byte("sa-token-v1\n"), 0o600); err != nil {
		t.Fatalf("write token v1: %v", err)
	}

	activeExpected := "Bearer sa-token-v1"
	var seenAuths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		seenAuths = append(seenAuths, auth)
		if auth != activeExpected {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"token expired"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":{"phase":"Running"}}`))
	}))
	defer srv.Close()

	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	prov, err := New(Config{
		APIServer:       srv.URL,
		Namespace:       "lyon-core",
		TokenPath:       tokenFile,
		TokenRefreshTTL: 60 * time.Second,
		HTTPClient:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	prov.SetClock(func() time.Time { return now })

	// 1. Uses v1 token initially.
	if _, err := prov.EnsureRunning(context.Background(), seams.WorkspaceSpec{WorkspaceID: "ws-rot"}); err != nil {
		t.Fatalf("EnsureRunning v1 failed: %v", err)
	}

	// 2. Token rotates on disk; server rejects v1 with 401 BEFORE TTL expires -> provisioner reloads and retries!
	if err := os.WriteFile(tokenFile, []byte("sa-token-v2\n"), 0o600); err != nil {
		t.Fatalf("write token v2: %v", err)
	}
	activeExpected = "Bearer sa-token-v2"
	if _, err := prov.EnsureRunning(context.Background(), seams.WorkspaceSpec{WorkspaceID: "ws-rot"}); err != nil {
		t.Fatalf("EnsureRunning 401-retry failed: %v", err)
	}

	// 3. Token rotates to v3 and clock advances past 60s TTL -> reloads proactively without 401!
	if err := os.WriteFile(tokenFile, []byte("sa-token-v3\n"), 0o600); err != nil {
		t.Fatalf("write token v3: %v", err)
	}
	activeExpected = "Bearer sa-token-v3"
	now = now.Add(61 * time.Second)
	if _, err := prov.EnsureRunning(context.Background(), seams.WorkspaceSpec{WorkspaceID: "ws-rot"}); err != nil {
		t.Fatalf("EnsureRunning TTL-refresh failed: %v", err)
	}

	if len(seenAuths) != 4 || seenAuths[0] != "Bearer sa-token-v1" || seenAuths[1] != "Bearer sa-token-v1" || seenAuths[2] != "Bearer sa-token-v2" || seenAuths[3] != "Bearer sa-token-v3" {
		t.Fatalf("unexpected auth rotation sequence: %v", seenAuths)
	}
}
func TestWorkspaceRuntimeClass(t *testing.T) {
	p := &Provisioner{}
	for _, name := range []string{"", "kata-fc", "runsc"} {
		t.Setenv("WORKSPACE_RUNTIME_CLASS", " "+name+" ")
		spec := p.BuildPodManifest(seams.WorkspaceSpec{}).Spec
		raw, _ := json.Marshal(spec)
		if spec.RuntimeClassName != name || strings.Contains(string(raw), "runtimeClassName") != (name != "") {
			t.Fatal(name, spec.RuntimeClassName)
		}
	}
}
