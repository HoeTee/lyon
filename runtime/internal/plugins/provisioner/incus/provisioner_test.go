package incus

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/king-ly01/lyon-core/internal/seams"
)

type testPKI struct {
	caPEM      []byte
	serverCert tls.Certificate
	clientCert []byte
	clientKey  []byte
	caCertPool *x509.CertPool
}

func generateTestPKI(t *testing.T) testPKI {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen ca key: %v", err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test-incus-ca"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatalf("create ca cert: %v", err)
	}
	caCert, _ := x509.ParseCertificate(caDER)
	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	pool := x509.NewCertPool()
	pool.AddCert(caCert)

	signLeaf := func(serial int64, cn string, ips []net.IP, eku x509.ExtKeyUsage) ([]byte, []byte) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatalf("gen leaf key: %v", err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{eku},
			IPAddresses:  ips,
			DNSNames:     []string{"localhost"},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caCert, &k.PublicKey, caKey)
		if err != nil {
			t.Fatalf("create leaf cert: %v", err)
		}
		keyDER, _ := x509.MarshalECPrivateKey(k)
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	}

	srvCertPEM, srvKeyPEM := signLeaf(2, "incus-server", []net.IP{net.ParseIP("127.0.0.1")}, x509.ExtKeyUsageServerAuth)
	srvCert, err := tls.X509KeyPair(srvCertPEM, srvKeyPEM)
	if err != nil {
		t.Fatalf("load server keypair: %v", err)
	}
	cliCertPEM, cliKeyPEM := signLeaf(3, "incus-client", nil, x509.ExtKeyUsageClientAuth)
	return testPKI{
		caPEM:      caPEM,
		serverCert: srvCert,
		clientCert: cliCertPEM,
		clientKey:  cliKeyPEM,
		caCertPool: pool,
	}
}

func TestIncusProvisionerMTLS(t *testing.T) {
	pki := generateTestPKI(t)

	var mu sync.Mutex
	instances := make(map[string]string) // name -> status

	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		mu.Lock()
		defer mu.Unlock()

		path := r.URL.Path
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(path, "/wait"):
			_ = json.NewEncoder(w).Encode(incusResp{Type: "sync", Status: "Success", StatusCode: 200})
		case r.Method == http.MethodPost && path == "/1.0/instances":
			var req struct {
				Name   string            `json:"name"`
				Config map[string]string `json:"config"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			if req.Config["environment.MODE"] != "CLOUD" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			instances[req.Name] = "Stopped"
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(incusResp{Type: "async", Operation: "/1.0/operations/op-create"})
		case r.Method == http.MethodGet && strings.HasPrefix(path, "/1.0/instances/"):
			name := strings.TrimPrefix(path, "/1.0/instances/")
			st, ok := instances[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(incusResp{Type: "error", Error: "not found"})
				return
			}
			meta, _ := json.Marshal(map[string]string{"name": name, "status": st})
			_ = json.NewEncoder(w).Encode(incusResp{Type: "sync", Status: "Success", Metadata: meta})
		case r.Method == http.MethodPut && strings.HasSuffix(path, "/state"):
			name := strings.TrimSuffix(strings.TrimPrefix(path, "/1.0/instances/"), "/state")
			if _, ok := instances[name]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var body struct {
				Action string `json:"action"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Action == "start" {
				instances[name] = "Running"
			} else if body.Action == "stop" {
				instances[name] = "Stopped"
			}
			_ = json.NewEncoder(w).Encode(incusResp{Type: "async", Operation: "/1.0/operations/op-state"})
		case r.Method == http.MethodDelete && strings.HasPrefix(path, "/1.0/instances/"):
			name := strings.TrimPrefix(path, "/1.0/instances/")
			if _, ok := instances[name]; !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			delete(instances, name)
			_ = json.NewEncoder(w).Encode(incusResp{Type: "sync", Status: "Success"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{pki.serverCert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    pki.caCertPool,
		MinVersion:   tls.VersionTLS12,
	}
	srv.StartTLS()
	defer srv.Close()

	prov, err := New(Config{
		Endpoint:          srv.URL,
		Project:           "lyon",
		ImageAlias:        "lyon-workspace",
		DefaultTunnelAddr: "cp:9090",
		ClientCertPEM:     pki.clientCert,
		ClientKeyPEM:      pki.clientKey,
		CACertPEM:         pki.caPEM,
	})
	if err != nil {
		t.Fatalf("New failed: %v", err)
	}
	if prov.Kind() != "incus" {
		t.Fatalf("expected kind incus, got %s", prov.Kind())
	}

	ctx := context.Background()
	ep, err := prov.EnsureRunning(ctx, seams.WorkspaceSpec{
		WorkspaceID: "ws-incus-1",
		UserID:      "u1",
		SessionID:   "s1",
		PairToken:   "pair_tok",
	})
	if err != nil {
		t.Fatalf("EnsureRunning create failed: %v", err)
	}
	if ep.Status != "RUNNING" || ep.InstanceRef != "lyon/lyon-ws-ws-incus-1" {
		t.Fatalf("unexpected endpoint: %+v", ep)
	}

	// Hibernate stops the container
	if err := prov.Hibernate(ctx, "ws-incus-1"); err != nil {
		t.Fatalf("Hibernate failed: %v", err)
	}
	mu.Lock()
	st := instances["lyon-ws-ws-incus-1"]
	mu.Unlock()
	if st != "Stopped" {
		t.Fatalf("expected Stopped after Hibernate, got %q", st)
	}

	// EnsureRunning restarts stopped container
	ep2, err := prov.EnsureRunning(ctx, seams.WorkspaceSpec{WorkspaceID: "ws-incus-1"})
	if err != nil || ep2.Status != "RUNNING" {
		t.Fatalf("EnsureRunning restart failed: ep=%+v err=%v", ep2, err)
	}

	// Destroy stops and deletes container
	if err := prov.Destroy(ctx, "ws-incus-1"); err != nil {
		t.Fatalf("Destroy failed: %v", err)
	}
	mu.Lock()
	_, stillExists := instances["lyon-ws-ws-incus-1"]
	mu.Unlock()
	if stillExists {
		t.Fatalf("expected container deleted after Destroy")
	}

	// Client without mTLS cert must fail handshake
	unauthProv, err := New(Config{Endpoint: srv.URL, CACertPEM: pki.caPEM})
	if err != nil {
		t.Fatalf("New unauth failed: %v", err)
	}
	if _, err := unauthProv.EnsureRunning(ctx, seams.WorkspaceSpec{WorkspaceID: "ws-fail"}); err == nil {
		t.Fatalf("expected mTLS failure without client certificate")
	}
}
