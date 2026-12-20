package incus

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
	"strings"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

// Config configures the Incus mTLS REST WorkspaceProvisioner.
type Config struct {
	Endpoint          string // e.g. "https://10.0.0.5:8443"
	Project           string // default "default"
	ImageAlias        string // default "lyon-workspace"
	Profile           string // default "default"
	DefaultTunnelAddr string
	ClientCertPEM     []byte
	ClientKeyPEM      []byte
	CACertPEM         []byte
	HTTPClient        *http.Client // optional override
	Timeout           time.Duration
}

// Provisioner implements seams.WorkspaceProvisioner against the Incus REST API over mTLS.
type Provisioner struct {
	endpoint          string
	project           string
	imageAlias        string
	profile           string
	defaultTunnelAddr string
	httpClient        *http.Client
}

var _ seams.WorkspaceProvisioner = (*Provisioner)(nil)

// New creates an Incus mTLS REST provisioner.
func New(cfg Config) (*Provisioner, error) {
	ep := strings.TrimRight(strings.TrimSpace(cfg.Endpoint), "/")
	if ep == "" {
		return nil, errors.New("incus endpoint is required")
	}
	if _, err := url.Parse(ep); err != nil {
		return nil, fmt.Errorf("invalid incus endpoint: %w", err)
	}
	project := strings.TrimSpace(cfg.Project)
	if project == "" {
		project = "default"
	}
	img := strings.TrimSpace(cfg.ImageAlias)
	if img == "" {
		img = "lyon-workspace"
	}
	profile := strings.TrimSpace(cfg.Profile)
	if profile == "" {
		profile = "default"
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	hc := cfg.HTTPClient
	if hc == nil {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if len(cfg.ClientCertPEM) > 0 && len(cfg.ClientKeyPEM) > 0 {
			cert, err := tls.X509KeyPair(cfg.ClientCertPEM, cfg.ClientKeyPEM)
			if err != nil {
				return nil, fmt.Errorf("load incus mTLS client keypair: %w", err)
			}
			tlsCfg.Certificates = []tls.Certificate{cert}
		}
		if len(cfg.CACertPEM) > 0 {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(cfg.CACertPEM) {
				return nil, errors.New("failed to parse incus CA certificate PEM")
			}
			tlsCfg.RootCAs = pool
		}
		hc = &http.Client{
			Timeout: timeout,
			Transport: &http.Transport{
				TLSClientConfig:     tlsCfg,
				TLSHandshakeTimeout: 10 * time.Second,
			},
		}
	}

	return &Provisioner{
		endpoint:          ep,
		project:           project,
		imageAlias:        img,
		profile:           profile,
		defaultTunnelAddr: strings.TrimSpace(cfg.DefaultTunnelAddr),
		httpClient:        hc,
	}, nil
}

func (p *Provisioner) Kind() string { return "incus" }

// InstanceName converts workspaceID into a valid Incus instance name.
func InstanceName(workspaceID string) string {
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

type incusResp struct {
	Type       string          `json:"type"` // "sync" | "async" | "error"
	Status     string          `json:"status"`
	StatusCode int             `json:"status_code"`
	Operation  string          `json:"operation,omitempty"`
	Error      string          `json:"error,omitempty"`
	Metadata   json.RawMessage `json:"metadata,omitempty"`
}

func (p *Provisioner) urlFor(path string) string {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%s%sproject=%s", p.endpoint, path, sep, url.QueryEscape(p.project))
}

func (p *Provisioner) do(ctx context.Context, method, path string, body any) (int, *incusResp, error) {
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.urlFor(path), r)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.httpClient.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
	if err != nil {
		return resp.StatusCode, nil, err
	}
	var parsed incusResp
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &parsed)
	}
	if resp.StatusCode == http.StatusNotFound {
		return resp.StatusCode, &parsed, nil
	}
	if resp.StatusCode >= 400 || parsed.Type == "error" {
		msg := parsed.Error
		if msg == "" {
			msg = strings.TrimSpace(string(raw))
		}
		return resp.StatusCode, &parsed, fmt.Errorf("incus %s %s HTTP %d: %s", method, path, resp.StatusCode, msg)
	}
	if parsed.Type == "async" && parsed.Operation != "" {
		if err := p.waitOperation(ctx, parsed.Operation); err != nil {
			return resp.StatusCode, &parsed, err
		}
	}
	return resp.StatusCode, &parsed, nil
}

func (p *Provisioner) waitOperation(ctx context.Context, opPath string) error {
	waitPath := strings.TrimRight(opPath, "/") + "/wait"
	status, resp, err := p.do(ctx, http.MethodGet, waitPath, nil)
	if err != nil {
		return err
	}
	if status >= 400 || (resp != nil && resp.Type == "error") {
		return fmt.Errorf("incus wait %s failed: %s", opPath, resp.Error)
	}
	return nil
}

func (p *Provisioner) EnsureRunning(ctx context.Context, ws seams.WorkspaceSpec) (seams.WorkspaceEndpoint, error) {
	name := InstanceName(ws.WorkspaceID)
	status, resp, err := p.do(ctx, http.MethodGet, "/1.0/instances/"+name, nil)
	if err != nil {
		return seams.WorkspaceEndpoint{}, err
	}

	if status == http.StatusOK && resp != nil {
		var meta struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(resp.Metadata, &meta)
		if strings.EqualFold(meta.Status, "Running") {
			return seams.WorkspaceEndpoint{
				WorkspaceID: ws.WorkspaceID,
				InstanceRef: p.project + "/" + name,
				Status:      "RUNNING",
			}, nil
		}
		// Start stopped instance
		if _, _, err := p.do(ctx, http.MethodPut, "/1.0/instances/"+name+"/state", map[string]any{
			"action":  "start",
			"timeout": 30,
		}); err != nil {
			return seams.WorkspaceEndpoint{}, err
		}
		return seams.WorkspaceEndpoint{
			WorkspaceID: ws.WorkspaceID,
			InstanceRef: p.project + "/" + name,
			Status:      "RUNNING",
		}, nil
	}

	tunnelAddr := strings.TrimSpace(ws.TunnelAddr)
	if tunnelAddr == "" {
		tunnelAddr = p.defaultTunnelAddr
	}
	createReq := map[string]any{
		"name":     name,
		"type":     "container",
		"profiles": []string{p.profile},
		"source": map[string]any{
			"type":  "image",
			"alias": p.imageAlias,
		},
		"config": map[string]string{
			"security.nesting":         "true",
			"environment.WORKSPACE_ID": ws.WorkspaceID,
			"environment.TUNNEL_ADDR":  tunnelAddr,
			"environment.PAIR_TOKEN":   ws.PairToken,
			"environment.MODE":         "CLOUD",
			"user.lyon.user_id":        ws.UserID,
			"user.lyon.session_id":     ws.SessionID,
		},
	}
	if _, _, err := p.do(ctx, http.MethodPost, "/1.0/instances", createReq); err != nil {
		return seams.WorkspaceEndpoint{}, err
	}
	if _, _, err := p.do(ctx, http.MethodPut, "/1.0/instances/"+name+"/state", map[string]any{
		"action":  "start",
		"timeout": 30,
	}); err != nil {
		return seams.WorkspaceEndpoint{}, err
	}
	return seams.WorkspaceEndpoint{
		WorkspaceID: ws.WorkspaceID,
		InstanceRef: p.project + "/" + name,
		Status:      "RUNNING",
	}, nil
}

// Hibernate gracefully stops the Incus container while preserving its rootfs/ZFS dataset.
func (p *Provisioner) Hibernate(ctx context.Context, workspaceID string) error {
	name := InstanceName(workspaceID)
	status, _, err := p.do(ctx, http.MethodPut, "/1.0/instances/"+name+"/state", map[string]any{
		"action":  "stop",
		"timeout": 30,
		"force":   false,
	})
	if status == http.StatusNotFound {
		return nil
	}
	return err
}

// Destroy stops (if running) and deletes the Incus instance.
func (p *Provisioner) Destroy(ctx context.Context, workspaceID string) error {
	name := InstanceName(workspaceID)
	status, resp, err := p.do(ctx, http.MethodGet, "/1.0/instances/"+name, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNotFound {
		return nil
	}
	if resp != nil {
		var meta struct {
			Status string `json:"status"`
		}
		_ = json.Unmarshal(resp.Metadata, &meta)
		if strings.EqualFold(meta.Status, "Running") {
			if _, _, err := p.do(ctx, http.MethodPut, "/1.0/instances/"+name+"/state", map[string]any{
				"action":  "stop",
				"timeout": 30,
				"force":   true,
			}); err != nil {
				return err
			}
		}
	}
	delStatus, _, err := p.do(ctx, http.MethodDelete, "/1.0/instances/"+name, nil)
	if delStatus == http.StatusNotFound {
		return nil
	}
	return err
}
