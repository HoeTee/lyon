package gateway

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/king-ly01/lyon-core/internal/core"
)

// legacyUnlistedV1Routes documents pre-existing /v1/ routes registered on PublicServer
// that are internal tunnel transport endpoints or legacy aliases not yet exposed in
// contracts/v1/openapi.yaml. New /v1/ routes MUST be added to openapi.yaml first
// (never append new product routes here).
var legacyUnlistedV1Routes = map[string]bool{
	"/v1/models/default":   true,
	"/v1/tunnel/connect":   true,
	"/v1/tunnel/poll":      true,
	"/v1/tunnel/reply":     true,
	"/v1/workspaces/{wid}": true,
}

func extractPublicServerV1Routes(t *testing.T, filePath string) map[string]bool {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filePath, nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", filePath, err)
	}
	routes := make(map[string]bool)
	ast.Inspect(f, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) < 1 {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "HandleFunc" {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		pattern, err := strconv.Unquote(lit.Value)
		if err != nil {
			return true
		}
		parts := strings.Fields(pattern)
		path := pattern
		if len(parts) == 2 {
			path = parts[1]
		}
		if strings.HasPrefix(path, "/v1/") {
			routes[path] = true
		}
		return true
	})
	if len(routes) == 0 {
		t.Fatalf("expected /v1/ routes in %s, found none", filePath)
	}
	return routes
}

func extractOpenAPIV1Routes(t *testing.T, openAPIPath string) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(openAPIPath)
	if err != nil {
		t.Fatalf("read %s: %v", openAPIPath, err)
	}
	re := regexp.MustCompile(`(?m)^  (/v1/[^:\s]+):`)
	matches := re.FindAllStringSubmatch(string(raw), -1)
	routes := make(map[string]bool, len(matches))
	for _, m := range matches {
		routes[m[1]] = true
	}
	if len(routes) == 0 {
		t.Fatalf("expected /v1/ paths in %s, found none", openAPIPath)
	}
	return routes
}

func TestPublicServerV1RouteParityWithOpenAPI(t *testing.T) {
	pubRoutes := extractPublicServerV1Routes(t, "public.go")
	oaRoutes := extractOpenAPIV1Routes(t, filepath.Join("..", "..", "..", "contracts", "v1", "openapi.yaml"))

	var missingFromOpenAPI []string
	for route := range pubRoutes {
		if oaRoutes[route] || legacyUnlistedV1Routes[route] {
			continue
		}
		missingFromOpenAPI = append(missingFromOpenAPI, route)
	}
	sort.Strings(missingFromOpenAPI)
	if len(missingFromOpenAPI) > 0 {
		t.Errorf("registered /v1/ routes missing from contracts/v1/openapi.yaml (update contract first): %v", missingFromOpenAPI)
	}

	var missingFromServer []string
	for route := range oaRoutes {
		if !pubRoutes[route] {
			missingFromServer = append(missingFromServer, route)
		}
	}
	sort.Strings(missingFromServer)
	if len(missingFromServer) > 0 {
		t.Errorf("contracts/v1/openapi.yaml /v1/ routes not registered on PublicServer: %v", missingFromServer)
	}
}

func TestCapabilitiesMetadataParity(t *testing.T) {
	srv := NewPublicServer(PublicConfig{})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/v1/capabilities", nil)
	srv.handleCapabilities(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		RuntimeVersion string `json:"runtime_version"`
		Budgets        struct {
			MaxSteps int `json:"max_steps"`
		} `json:"budgets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode capabilities: %v", err)
	}
	if resp.RuntimeVersion != "4.6.0" {
		t.Fatalf("runtime_version = %q, want %q", resp.RuntimeVersion, "4.6.0")
	}
	if resp.Budgets.MaxSteps != core.DefaultMaxStepsPerTurn {
		t.Fatalf("budgets.max_steps = %d, want %d (core.DefaultMaxStepsPerTurn)", resp.Budgets.MaxSteps, core.DefaultMaxStepsPerTurn)
	}
}
