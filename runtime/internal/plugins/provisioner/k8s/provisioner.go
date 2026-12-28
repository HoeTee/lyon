package k8s

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/king-ly01/lyon-core/internal/desktopconfig"
	"github.com/king-ly01/lyon-core/internal/seams"
)

const (
	defaultNamespace      = "lyon-core"
	defaultWorkspaceImage = "lyon-workspace:dev"
	defaultDinDImage      = "docker:27-dind-rootless"
	defaultDaemonUID      = int64(10001)
	defaultWorkspaceUID   = int64(10002)
	defaultShmSizeLimit   = "512Mi"
	defaultCPURequest     = "100m"
	defaultMemoryRequest  = "128Mi"
	defaultCPULimit       = "2"
	defaultMemoryLimit    = "2Gi"
	saTokenPath           = "/var/run/secrets/kubernetes.io/serviceaccount/token"
	saCACertPath          = "/var/run/secrets/kubernetes.io/serviceaccount/ca.crt"
	saNamespacePath       = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"
	defaultSATokenTTL     = 60 * time.Second
)

// ForbiddenEnvKeys lists environment variables that MUST NEVER be overwritten in workspace pods
// (per spec/07-deploy-slices.md §2.1 & spec/05-hands-daemon-protocol.md §4).
var ForbiddenEnvKeys = map[string]bool{
	"GOMODCACHE":               true,
	"PLAYWRIGHT_BROWSERS_PATH": true,
	"XDG_CACHE_HOME":           true,
}

// Config configures the Kubernetes Pod WorkspaceProvisioner.
type Config struct {
	APIServer          string        // e.g. "https://10.96.0.1:443"; auto-detected from KUBERNETES_SERVICE_HOST/PORT if empty
	Namespace          string        // default "lyon-core"
	BearerToken        string        // static token override; when empty, auto-refreshes from TokenPath (default SA token file)
	TokenPath          string        // defaults to /var/run/secrets/kubernetes.io/serviceaccount/token
	TokenRefreshTTL    time.Duration // defaults to 60s
	CACertPEM          []byte        // auto-loaded from ServiceAccount ca.crt if empty
	HTTPClient         *http.Client
	WorkspaceImage     string            // default "lyon-workspace:dev"
	ImagePullPolicy    string            // default "IfNotPresent"
	DinDImage          string            // default "docker:27-dind-rootless"
	EnableDinD         *bool             // default true in cloud profile
	DefaultTunnelAddr  string            // fallback if WorkspaceSpec.TunnelAddr is empty
	DaemonUID          int64             // default 10001 (ws-daemon system UID)
	WorkspaceUID       int64             // default 10002 (unprivileged user command UID)
	ServiceAccountName string            // optional Pod serviceAccountName
	EnablePVC          bool              // persist /workspace & /var/lib/ws-daemon via per-workspace PVC instead of EmptyDir
	PVCStorageClass    string            // optional StorageClassName (e.g. "local-path")
	PVCSize            string            // default "5Gi"
	ShmSizeLimit       string            // default "512Mi" for Chromium stability
	CPURequest         string            // default "100m"
	MemoryRequest      string            // default "128Mi"
	CPULimit           string            // default "2"
	MemoryLimit        string            // default "2Gi"
	ExtraEnv           map[string]string // optional extra env vars (forbidden keys are strictly filtered out)
}

// Provisioner implements seams.WorkspaceProvisioner using pure stdlib HTTP against the Kubernetes API.
type Provisioner struct {
	apiServer          string
	namespace          string
	staticToken        string
	tokenPath          string
	tokenTTL           time.Duration
	tokenMu            sync.RWMutex
	cachedToken        string
	tokenFetchedAt     time.Time
	nowFn              func() time.Time
	httpClient         *http.Client
	workspaceImage     string
	imagePullPolicy    string
	dindImage          string
	enableDinD         bool
	defaultTunnelAddr  string
	daemonUID          int64
	workspaceUID       int64
	serviceAccountName string
	enablePVC          bool
	pvcStorageClass    string
	pvcSize            string
	shmSizeLimit       string
	cpuRequest         string
	memoryRequest      string
	cpuLimit           string
	memoryLimit        string
	extraEnv           map[string]string
}

var _ seams.WorkspaceProvisioner = (*Provisioner)(nil)

// New creates a Kubernetes Pod provisioner. When APIServer/BearerToken/CACertPEM are omitted,
// it attempts to load standard Kubernetes in-cluster ServiceAccount configuration.
func New(cfg Config) (*Provisioner, error) {
	apiServer := strings.TrimRight(strings.TrimSpace(cfg.APIServer), "/")
	if apiServer == "" {
		host := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST"))
		port := strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_PORT"))
		if host == "" {
			return nil, errors.New("k8s APIServer not configured and KUBERNETES_SERVICE_HOST is empty")
		}
		if port == "" {
			port = "443"
		}
		if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
			host = "[" + host + "]"
		}
		apiServer = "https://" + host + ":" + port
	}

	ns := strings.TrimSpace(cfg.Namespace)
	if ns == "" {
		if raw, err := os.ReadFile(saNamespacePath); err == nil && strings.TrimSpace(string(raw)) != "" {
			ns = strings.TrimSpace(string(raw))
		} else {
			ns = defaultNamespace
		}
	}

	staticToken := strings.TrimSpace(cfg.BearerToken)
	tokenPath := strings.TrimSpace(cfg.TokenPath)
	if tokenPath == "" {
		tokenPath = saTokenPath
	}
	tokenTTL := cfg.TokenRefreshTTL
	if tokenTTL <= 0 {
		tokenTTL = defaultSATokenTTL
	}
	var initialToken string
	var fetchedAt time.Time
	if staticToken == "" {
		if raw, err := os.ReadFile(tokenPath); err == nil {
			initialToken = strings.TrimSpace(string(raw))
			fetchedAt = time.Now()
		}
	}

	hc := cfg.HTTPClient
	if hc == nil {
		caPEM := cfg.CACertPEM
		if len(caPEM) == 0 {
			if raw, err := os.ReadFile(saCACertPath); err == nil {
				caPEM = raw
			}
		}
		tr := &http.Transport{TLSHandshakeTimeout: 10 * time.Second}
		if len(caPEM) > 0 {
			pool := x509.NewCertPool()
			if pool.AppendCertsFromPEM(caPEM) {
				tr.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
			}
		}
		hc = &http.Client{Timeout: 30 * time.Second, Transport: tr}
	}

	wsImage := strings.TrimSpace(cfg.WorkspaceImage)
	if wsImage == "" {
		wsImage = defaultWorkspaceImage
	}
	pullPolicy := strings.TrimSpace(cfg.ImagePullPolicy)
	if pullPolicy == "" {
		pullPolicy = "IfNotPresent"
	}
	dindImg := strings.TrimSpace(cfg.DinDImage)
	if dindImg == "" {
		dindImg = defaultDinDImage
	}
	enableDinD := true
	if cfg.EnableDinD != nil {
		enableDinD = *cfg.EnableDinD
	}
	daemonUID := cfg.DaemonUID
	if daemonUID <= 0 {
		daemonUID = defaultDaemonUID
	}
	wsUID := cfg.WorkspaceUID
	if wsUID <= 0 {
		wsUID = defaultWorkspaceUID
	}

	extra := make(map[string]string)
	for k, v := range cfg.ExtraEnv {
		if ForbiddenEnvKeys[k] {
			continue
		}
		extra[k] = v
	}

	pvcSize := strings.TrimSpace(cfg.PVCSize)
	if pvcSize == "" {
		pvcSize = "5Gi"
	}
	shmSize := strings.TrimSpace(cfg.ShmSizeLimit)
	if shmSize == "" {
		shmSize = defaultShmSizeLimit
	}
	cpuReq := strings.TrimSpace(cfg.CPURequest)
	if cpuReq == "" {
		cpuReq = defaultCPURequest
	}
	memReq := strings.TrimSpace(cfg.MemoryRequest)
	if memReq == "" {
		memReq = defaultMemoryRequest
	}
	cpuLim := strings.TrimSpace(cfg.CPULimit)
	if cpuLim == "" {
		cpuLim = defaultCPULimit
	}
	memLim := strings.TrimSpace(cfg.MemoryLimit)
	if memLim == "" {
		memLim = defaultMemoryLimit
	}

	return &Provisioner{
		apiServer:          apiServer,
		namespace:          ns,
		staticToken:        staticToken,
		tokenPath:          tokenPath,
		tokenTTL:           tokenTTL,
		cachedToken:        initialToken,
		tokenFetchedAt:     fetchedAt,
		nowFn:              time.Now,
		httpClient:         hc,
		workspaceImage:     wsImage,
		imagePullPolicy:    pullPolicy,
		dindImage:          dindImg,
		enableDinD:         enableDinD,
		defaultTunnelAddr:  strings.TrimSpace(cfg.DefaultTunnelAddr),
		daemonUID:          daemonUID,
		workspaceUID:       wsUID,
		serviceAccountName: strings.TrimSpace(cfg.ServiceAccountName),
		enablePVC:          cfg.EnablePVC,
		pvcStorageClass:    strings.TrimSpace(cfg.PVCStorageClass),
		pvcSize:            pvcSize,
		shmSizeLimit:       shmSize,
		cpuRequest:         cpuReq,
		memoryRequest:      memReq,
		cpuLimit:           cpuLim,
		memoryLimit:        memLim,
		extraEnv:           extra,
	}, nil
}

func (p *Provisioner) Kind() string { return "k8s-pod" }

// PodName maps a workspaceID to a RFC-1123 compliant Kubernetes Pod name.
func PodName(workspaceID string) string {
	var b strings.Builder
	b.WriteString("lyon-ws-")
	for _, r := range strings.ToLower(workspaceID) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	name := strings.TrimRight(b.String(), "-")
	if len(name) > 63 {
		name = strings.TrimRight(name[:63], "-")
	}
	return name
}

// PVCName maps a workspaceID to a RFC-1123 compliant PersistentVolumeClaim name.
func PVCName(workspaceID string) string {
	name := strings.Replace(PodName(workspaceID), "lyon-ws-", "lyon-pvc-", 1)
	if len(name) > 63 {
		name = strings.TrimRight(name[:63], "-")
	}
	return name
}

// --- Minimal Kubernetes Pod & PVC manifest structs ---

type PVCManifest struct {
	APIVersion string     `json:"apiVersion"`
	Kind       string     `json:"kind"`
	Metadata   ObjectMeta `json:"metadata"`
	Spec       PVCSpec    `json:"spec"`
}

type PVCSpec struct {
	AccessModes      []string     `json:"accessModes"`
	StorageClassName *string      `json:"storageClassName,omitempty"`
	Resources        ResourceReqs `json:"resources"`
}

type PodSecurityContext struct {
	FSGroup *int64 `json:"fsGroup,omitempty"`
}

type PVCVolumeSource struct {
	ClaimName string `json:"claimName"`
}

type PodManifest struct {
	APIVersion string     `json:"apiVersion"`
	Kind       string     `json:"kind"`
	Metadata   ObjectMeta `json:"metadata"`
	Spec       PodSpec    `json:"spec"`
	Status     *PodStatus `json:"status,omitempty"`
}

type ObjectMeta struct {
	Name      string            `json:"name"`
	Namespace string            `json:"namespace,omitempty"`
	Labels    map[string]string `json:"labels,omitempty"`
}

type PodSpec struct {
	RuntimeClassName              string              `json:"runtimeClassName,omitempty"`
	RestartPolicy                 string              `json:"restartPolicy"`
	ServiceAccountName            string              `json:"serviceAccountName,omitempty"`
	AutomountServiceAccountToken  *bool               `json:"automountServiceAccountToken,omitempty"`
	TerminationGracePeriodSeconds *int64              `json:"terminationGracePeriodSeconds,omitempty"`
	SecurityContext               *PodSecurityContext `json:"securityContext,omitempty"`
	InitContainers                []Container         `json:"initContainers,omitempty"`
	Containers                    []Container         `json:"containers"`
	Volumes                       []Volume            `json:"volumes,omitempty"`
}

type Container struct {
	Name            string           `json:"name"`
	Image           string           `json:"image"`
	ImagePullPolicy string           `json:"imagePullPolicy,omitempty"`
	Command         []string         `json:"command,omitempty"`
	Args            []string         `json:"args,omitempty"`
	Env             []EnvVar         `json:"env,omitempty"`
	SecurityContext *SecurityContext `json:"securityContext,omitempty"`
	VolumeMounts    []VolumeMount    `json:"volumeMounts,omitempty"`
	Resources       *ResourceReqs    `json:"resources,omitempty"`
}

type EnvVar struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type SecurityContext struct {
	Privileged               *bool           `json:"privileged,omitempty"`
	RunAsUser                *int64          `json:"runAsUser,omitempty"`
	RunAsGroup               *int64          `json:"runAsGroup,omitempty"`
	RunAsNonRoot             *bool           `json:"runAsNonRoot,omitempty"`
	AllowPrivilegeEscalation *bool           `json:"allowPrivilegeEscalation,omitempty"`
	SeccompProfile           *SeccompProfile `json:"seccompProfile,omitempty"`
}

type SeccompProfile struct {
	Type string `json:"type"`
}

type VolumeMount struct {
	Name      string `json:"name"`
	MountPath string `json:"mountPath"`
	SubPath   string `json:"subPath,omitempty"`
	ReadOnly  bool   `json:"readOnly,omitempty"`
}

type Volume struct {
	Name                  string           `json:"name"`
	EmptyDir              *EmptyDirSource  `json:"emptyDir,omitempty"`
	HostPath              *HostPathSource  `json:"hostPath,omitempty"`
	PersistentVolumeClaim *PVCVolumeSource `json:"persistentVolumeClaim,omitempty"`
}

type EmptyDirSource struct {
	Medium    string `json:"medium,omitempty"`
	SizeLimit string `json:"sizeLimit,omitempty"`
}

type HostPathSource struct {
	Path string `json:"path"`
	Type string `json:"type,omitempty"`
}

type ResourceReqs struct {
	Requests map[string]string `json:"requests,omitempty"`
	Limits   map[string]string `json:"limits,omitempty"`
}

type PodStatus struct {
	Phase string `json:"phase"`
	PodIP string `json:"podIP,omitempty"`
}

// BuildPodManifest constructs the cloud workspace Pod spec strictly adhering to spec/07-deploy-slices.md §2.1.
func (p *Provisioner) BuildPodManifest(ws seams.WorkspaceSpec) *PodManifest {
	tunnelAddr := strings.TrimSpace(ws.TunnelAddr)
	if tunnelAddr == "" {
		tunnelAddr = p.defaultTunnelAddr
	}
	profile := strings.TrimSpace(ws.ImageProfile)
	if profile == "" {
		profile = "dev"
	}

	env := []EnvVar{
		{Name: "WORKSPACE_ID", Value: ws.WorkspaceID},
		{Name: "TUNNEL_ADDR", Value: tunnelAddr},
		{Name: "PAIR_TOKEN", Value: ws.PairToken},
		{Name: "MODE", Value: "CLOUD"},
		{Name: desktopconfig.EnabledEnv, Value: fmt.Sprint(desktopconfig.Enabled())},
		{Name: desktopconfig.MaxEnv, Value: fmt.Sprint(desktopconfig.MaxDisplays())},
		{Name: "LYON_DAEMON_UID", Value: fmt.Sprintf("%d", p.daemonUID)},
		{Name: "LYON_WORKSPACE_UID", Value: fmt.Sprintf("%d", p.workspaceUID)},
	}
	if p.enableDinD {
		env = append(env, EnvVar{Name: "DOCKER_HOST", Value: "unix:///var/run/dind/docker.sock"})
	}
	proxy := strings.TrimSpace(os.Getenv("WORKSPACE_EGRESS_PROXY_URL"))
	if u, err := url.Parse(proxy); err == nil && (u.Scheme == "http" || u.Scheme == "https") &&
		u.Hostname() != "" && u.User == nil && !strings.ContainsAny(proxy, "@$") &&
		(u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == "" {
		env = append(env,
			EnvVar{Name: "HTTP_PROXY", Value: proxy},
			EnvVar{Name: "HTTPS_PROXY", Value: proxy},
			EnvVar{Name: "NO_PROXY", Value: "127.0.0.1,localhost,.svc,.cluster.local,172.18.0.2"},
		)
	}
	for k, v := range p.extraEnv {
		switch strings.ToUpper(k) {
		case "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "WORKSPACE_EGRESS_PROXY_URL":
			continue
		}
		if ForbiddenEnvKeys[k] || k == desktopconfig.EnabledEnv || k == desktopconfig.MaxEnv || k == desktopconfig.LegacyEnv {
			continue
		}
		env = append(env, EnvVar{Name: k, Value: v})
	}

	var mainMounts []VolumeMount
	if p.enablePVC {
		mainMounts = []VolumeMount{
			{Name: "workspace-data", MountPath: "/workspace", SubPath: "workspace"},
			{Name: "workspace-data", MountPath: "/var/lib/ws-daemon", SubPath: "state"},
			{Name: "dshm", MountPath: "/dev/shm"},
			{Name: "cpu-online", MountPath: "/sys/devices/system/cpu/online", ReadOnly: true},
		}
	} else {
		mainMounts = []VolumeMount{
			{Name: "workspace-data", MountPath: "/workspace"},
			{Name: "dshm", MountPath: "/dev/shm"},
			{Name: "cpu-online", MountPath: "/sys/devices/system/cpu/online", ReadOnly: true},
		}
	}
	if p.enableDinD {
		mainMounts = append(mainMounts, VolumeMount{Name: "dind-sock", MountPath: "/var/run/dind"})
	}

	daemonUID := p.daemonUID
	nonRoot := true
	allowEsc := false
	automountFalse := false
	grace := int64(30)

	containers := []Container{
		{
			Name:            "workspace",
			Image:           p.workspaceImage,
			ImagePullPolicy: p.imagePullPolicy,
			Env:             env,
			SecurityContext: &SecurityContext{
				RunAsUser:                &daemonUID,
				RunAsGroup:               &daemonUID,
				RunAsNonRoot:             &nonRoot,
				AllowPrivilegeEscalation: &allowEsc,
			},
			VolumeMounts: mainMounts,
			Resources: &ResourceReqs{
				Requests: map[string]string{"cpu": p.cpuRequest, "memory": p.memoryRequest},
				Limits:   map[string]string{"cpu": p.cpuLimit, "memory": p.memoryLimit},
			},
		},
	}

	wsVol := Volume{Name: "workspace-data", EmptyDir: &EmptyDirSource{}}
	var podSC *PodSecurityContext
	var initContainers []Container
	if p.enablePVC {
		wsVol = Volume{Name: "workspace-data", PersistentVolumeClaim: &PVCVolumeSource{ClaimName: PVCName(ws.WorkspaceID)}}
		fsGroup := p.daemonUID
		podSC = &PodSecurityContext{FSGroup: &fsGroup}
		rootUID := int64(0)
		initCmd := fmt.Sprintf(
			"mkdir -p /pvc/workspace /pvc/state && chown %d:%d /pvc/workspace && chmod 2775 /pvc/workspace && chown %d:%d /pvc/state && chmod 0755 /pvc/state",
			p.workspaceUID, p.daemonUID, p.daemonUID, p.daemonUID,
		)
		initContainers = []Container{
			{
				Name:            "init-workspace-dirs",
				Image:           p.workspaceImage,
				ImagePullPolicy: p.imagePullPolicy,
				Command:         []string{"/bin/sh", "-c"},
				Args:            []string{initCmd},
				SecurityContext: &SecurityContext{
					RunAsUser:  &rootUID,
					RunAsGroup: &rootUID,
				},
				VolumeMounts: []VolumeMount{
					{Name: "workspace-data", MountPath: "/pvc"},
				},
			},
		}
	}
	volumes := []Volume{
		wsVol,
		{Name: "dshm", EmptyDir: &EmptyDirSource{Medium: "Memory", SizeLimit: p.shmSizeLimit}},
		{Name: "cpu-online", HostPath: &HostPathSource{Path: "/sys/devices/system/cpu/online", Type: "File"}},
	}

	if p.enableDinD {
		privTrue := true
		containers = append(containers, Container{
			Name:            "dind",
			Image:           p.dindImage,
			ImagePullPolicy: p.imagePullPolicy,
			Args:            []string{"--host=unix:///var/run/dind/docker.sock"},
			Env:             []EnvVar{{Name: "DOCKER_TLS_CERTDIR", Value: ""}},
			SecurityContext: &SecurityContext{
				Privileged:     &privTrue,
				SeccompProfile: &SeccompProfile{Type: "Unconfined"},
			},
			VolumeMounts: []VolumeMount{
				{Name: "dind-sock", MountPath: "/var/run/dind"},
				{Name: "dind-storage", MountPath: "/home/rootless/.local/share/docker"},
			},
			Resources: &ResourceReqs{
				Requests: map[string]string{"cpu": "100m", "memory": "256Mi"},
				Limits:   map[string]string{"cpu": "2", "memory": "1Gi"},
			},
		})
		volumes = append(volumes,
			Volume{Name: "dind-sock", EmptyDir: &EmptyDirSource{}},
			Volume{Name: "dind-storage", EmptyDir: &EmptyDirSource{}},
		)
	}

	return &PodManifest{
		APIVersion: "v1",
		Kind:       "Pod",
		Metadata: ObjectMeta{
			Name:      PodName(ws.WorkspaceID),
			Namespace: p.namespace,
			Labels: map[string]string{
				"app":               "lyon-workspace",
				"lyon.workspace_id": ws.WorkspaceID,
				"lyon.user_id":      ws.UserID,
				"lyon.session_id":   ws.SessionID,
				"lyon.profile":      profile,
			},
		},
		Spec: PodSpec{
			RuntimeClassName:              strings.TrimSpace(os.Getenv("WORKSPACE_RUNTIME_CLASS")),
			RestartPolicy:                 "Never",
			ServiceAccountName:            p.serviceAccountName,
			AutomountServiceAccountToken:  &automountFalse,
			TerminationGracePeriodSeconds: &grace,
			SecurityContext:               podSC,
			InitContainers:                initContainers,
			Containers:                    containers,
			Volumes:                       volumes,
		},
	}
}

func (p *Provisioner) pvcURL(name string) string {
	base := fmt.Sprintf("%s/api/v1/namespaces/%s/persistentvolumeclaims", p.apiServer, p.namespace)
	if name == "" {
		return base
	}
	return base + "/" + name
}

func (p *Provisioner) ensureWorkspacePVC(ctx context.Context, ws seams.WorkspaceSpec) error {
	if !p.enablePVC {
		return nil
	}
	name := PVCName(ws.WorkspaceID)
	var sc *string
	if p.pvcStorageClass != "" {
		v := p.pvcStorageClass
		sc = &v
	}
	pvc := &PVCManifest{
		APIVersion: "v1",
		Kind:       "PersistentVolumeClaim",
		Metadata: ObjectMeta{
			Name:      name,
			Namespace: p.namespace,
			Labels: map[string]string{
				"app":               "lyon-workspace",
				"lyon.workspace_id": ws.WorkspaceID,
				"lyon.user_id":      ws.UserID,
			},
		},
		Spec: PVCSpec{
			AccessModes:      []string{"ReadWriteOnce"},
			StorageClassName: sc,
			Resources: ResourceReqs{
				Requests: map[string]string{"storage": p.pvcSize},
			},
		},
	}
	status, raw, err := p.doJSON(ctx, http.MethodPost, p.pvcURL(""), pvc)
	if err != nil {
		return fmt.Errorf("create pvc %s: %w", name, err)
	}
	if status == http.StatusOK || status == http.StatusCreated || status == http.StatusConflict {
		return nil
	}
	return fmt.Errorf("k8s create pvc %s HTTP %d: %s", name, status, strings.TrimSpace(string(raw)))
}

func (p *Provisioner) podURL(podName string) string {
	base := fmt.Sprintf("%s/api/v1/namespaces/%s/pods", p.apiServer, p.namespace)
	if podName == "" {
		return base
	}
	return base + "/" + podName
}

func (p *Provisioner) now() time.Time {
	if p.nowFn != nil {
		return p.nowFn()
	}
	return time.Now()
}

// SetClock overrides the internal clock (for deterministic token rotation tests).
func (p *Provisioner) SetClock(fn func() time.Time) {
	p.tokenMu.Lock()
	p.nowFn = fn
	p.tokenMu.Unlock()
}

func (p *Provisioner) getBearerToken(forceRefresh bool) string {
	if p.staticToken != "" {
		return p.staticToken
	}
	if p.tokenPath == "" {
		return ""
	}
	now := p.now()
	if !forceRefresh {
		p.tokenMu.RLock()
		tok := p.cachedToken
		fresh := tok != "" && !p.tokenFetchedAt.IsZero() && now.Sub(p.tokenFetchedAt) < p.tokenTTL
		p.tokenMu.RUnlock()
		if fresh {
			return tok
		}
	}
	p.tokenMu.Lock()
	defer p.tokenMu.Unlock()
	if !forceRefresh && p.cachedToken != "" && !p.tokenFetchedAt.IsZero() && now.Sub(p.tokenFetchedAt) < p.tokenTTL {
		return p.cachedToken
	}
	if raw, err := os.ReadFile(p.tokenPath); err == nil {
		p.cachedToken = strings.TrimSpace(string(raw))
		p.tokenFetchedAt = now
	}
	return p.cachedToken
}

func (p *Provisioner) doJSON(ctx context.Context, method, rawURL string, body any) (int, []byte, error) {
	var bodyBytes []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		bodyBytes = b
	}

	doOnce := func(token string) (int, []byte, error) {
		var r io.Reader
		if bodyBytes != nil {
			r = bytes.NewReader(bodyBytes)
		}
		req, err := http.NewRequestWithContext(ctx, method, rawURL, r)
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Accept", "application/json")
		if bodyBytes != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := p.httpClient.Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		return resp.StatusCode, raw, err
	}

	token := p.getBearerToken(false)
	status, raw, err := doOnce(token)
	if err == nil && status == http.StatusUnauthorized && p.staticToken == "" && p.tokenPath != "" {
		// ServiceAccount projected token may have rotated: force-reload and retry once.
		refreshed := p.getBearerToken(true)
		if refreshed != "" && refreshed != token {
			return doOnce(refreshed)
		}
	}
	return status, raw, err
}

func (p *Provisioner) EnsureRunning(ctx context.Context, ws seams.WorkspaceSpec) (seams.WorkspaceEndpoint, error) {
	podName := PodName(ws.WorkspaceID)

	// 1. Check if pod already exists.
	status, raw, err := p.doJSON(ctx, http.MethodGet, p.podURL(podName), nil)
	if err != nil {
		return seams.WorkspaceEndpoint{}, err
	}
	if status == http.StatusOK {
		var existing PodManifest
		_ = json.Unmarshal(raw, &existing)
		phase := "CREATING"
		if existing.Status != nil && existing.Status.Phase == "Running" {
			phase = "RUNNING"
		}
		return seams.WorkspaceEndpoint{
			WorkspaceID: ws.WorkspaceID,
			InstanceRef: p.namespace + "/" + podName,
			Status:      phase,
		}, nil
	}
	if status != http.StatusNotFound {
		return seams.WorkspaceEndpoint{}, fmt.Errorf("k8s get pod %s HTTP %d: %s", podName, status, strings.TrimSpace(string(raw)))
	}

	// 2. Ensure persistent workspace PVC (if enabled) and create pod.
	if err := p.ensureWorkspacePVC(ctx, ws); err != nil {
		return seams.WorkspaceEndpoint{}, err
	}
	manifest := p.BuildPodManifest(ws)
	status, raw, err = p.doJSON(ctx, http.MethodPost, p.podURL(""), manifest)
	if err != nil {
		return seams.WorkspaceEndpoint{}, err
	}
	if status == http.StatusConflict {
		return seams.WorkspaceEndpoint{
			WorkspaceID: ws.WorkspaceID,
			InstanceRef: p.namespace + "/" + podName,
			Status:      "CREATING",
		}, nil
	}
	if status < 200 || status >= 300 {
		return seams.WorkspaceEndpoint{}, fmt.Errorf("k8s create pod %s HTTP %d: %s", podName, status, strings.TrimSpace(string(raw)))
	}
	return seams.WorkspaceEndpoint{
		WorkspaceID: ws.WorkspaceID,
		InstanceRef: p.namespace + "/" + podName,
		Status:      "CREATING",
	}, nil
}

// Hibernate deletes the cloud pod to reclaim RAM/CPU after OSS snapshot flush.
func (p *Provisioner) Hibernate(ctx context.Context, workspaceID string) error {
	return p.deletePod(ctx, workspaceID)
}

// Destroy terminates and removes the cloud workspace pod.
func (p *Provisioner) Destroy(ctx context.Context, workspaceID string) error {
	return p.deletePod(ctx, workspaceID)
}

func (p *Provisioner) deletePod(ctx context.Context, workspaceID string) error {
	podName := PodName(workspaceID)
	body := map[string]any{
		"propagationPolicy": "Background",
	}
	status, raw, err := p.doJSON(ctx, http.MethodDelete, p.podURL(podName), body)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound || (status >= 200 && status < 300) {
		return nil
	}
	return fmt.Errorf("k8s delete pod %s HTTP %d: %s", podName, status, strings.TrimSpace(string(raw)))
}
