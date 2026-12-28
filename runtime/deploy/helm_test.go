package deploy_test

import (
	"os/exec"
	"strings"
	"testing"
)

func TestSearxngHelm(t *testing.T) {
	if _, err := exec.LookPath("helm"); err != nil {
		t.Skip("helm not installed")
	}
	for _, tc := range []struct {
		name, profile  string
		enabled, proxy bool
		extra          []string
	}{
		{"production", "prod", false, false, nil},
		{"k3d", "k3d", true, false, nil},
		{"disabled", "k3d", false, true, []string{"--set", "searxng.enabled=false", "--set", "controlPlane.noProxy=custom.internal"}},
		{"local", "k3d", true, true, []string{"-f", "helm/values-k3d-local.example.yaml"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"template", "lyon", "helm", "-f", "helm/values-" + tc.profile + ".yaml"}, tc.extra...)
			if tc.proxy {
				args = append(args, "--set", "controlPlane.proxySecretName=operator-proxy")
			}
			out, err := exec.Command("helm", args...).Output()
			if err != nil {
				t.Fatal(err)
			}
			docs := map[string]string{}
			for _, doc := range strings.Split(string(out), "\n---\n") {
				source, _, _ := strings.Cut(doc, "\napiVersion:")
				_, file, _ := strings.Cut(source, "templates/")
				docs[file] += doc
			}
			control, search := docs["control-plane.yaml"], docs["searxng.yaml"]
			if control == "" || (search != "") != tc.enabled || strings.Contains(control, "name: SEARXNG_URL") != tc.enabled {
				t.Fatal("unexpected service or control-plane configuration")
			}
			if tc.enabled {
				if !strings.Contains(control, `value: "http://lyon-searxng:8080"`) {
					t.Error("wrong service URL")
				}
				for _, field := range []string{"kind: Deployment", "kind: Service", "type: ClusterIP", "port: 8080", "formats: [html, json]", "kind: Secret", "key: SEARXNG_SECRET", "mountPath: /etc/searxng/settings.yml"} {
					if !strings.Contains(search, field) {
						t.Errorf("missing %s", field)
					}
				}
				if strings.Contains(search, "lyon-control-ai-secrets") || strings.Contains(search, "envFrom:") {
					t.Error("unexpected bulk secret access")
				}
			}
			for file, doc := range docs {
				if file != "control-plane.yaml" && strings.Contains(doc, "SEARXNG_URL") {
					t.Errorf("unexpected search URL in %s", file)
				}
				wantProxy := tc.proxy && (file == "control-plane.yaml" || file == "searxng.yaml")
				fields := strings.Join(strings.Fields(doc), " ")
				bypass := "127.0.0.1,localhost,10.42.0.0/16,10.43.0.0/16,172.18.0.0/16,.svc,.cluster.local,lyon-postgres,lyon-redis,lyon-minio,lyon-searxng,lyon-control-http,lyon-control-internal,lyon-control-relay,lyon-control-tunnel,lyon-control-egress"
				if tc.name == "disabled" {
					bypass = "custom.internal"
				}
				if strings.Contains(fields, "name: NO_PROXY") != wantProxy || strings.Contains(fields, `name: NO_PROXY value: "`+bypass+`"`) != wantProxy || strings.Count(fields, "name: HTTP_PROXY") != strings.Count(fields, "name: NO_PROXY") {
					t.Errorf("incorrect NO_PROXY in %s", file)
				}
				for _, key := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
					ref := "name: " + key + ` valueFrom: secretKeyRef: name: "operator-proxy" key: ` + key
					if strings.Contains(fields, "name: "+key) != wantProxy || strings.Contains(fields, ref) != wantProxy {
						t.Errorf("incorrect %s reference in %s", key, file)
					}
				}
			}
		})
	}
}
