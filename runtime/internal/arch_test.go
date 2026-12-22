package internal_test

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func collectImports(t *testing.T, rootDir string, includeTests bool) map[string][]string {
	t.Helper()
	fset := token.NewFileSet()
	out := make(map[string][]string)

	err := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		if !includeTests && strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		var imps []string
		for _, imp := range f.Imports {
			v, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				t.Fatalf("unquote import %s in %s: %v", imp.Path.Value, path, err)
			}
			imps = append(imps, v)
		}
		rel, _ := filepath.Rel(rootDir, path)
		out[rel] = imps
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", rootDir, err)
	}
	if len(out) == 0 {
		t.Fatalf("no Go files found under %s", rootDir)
	}
	return out
}

func isStdlibImport(pkg string) bool {
	first := pkg
	if idx := strings.IndexByte(pkg, '/'); idx >= 0 {
		first = pkg[:idx]
	}
	return !strings.ContainsRune(first, '.')
}

func TestArchitectureDAG(t *testing.T) {
	t.Run("sdk imports only Go stdlib and lyon-sdk", func(t *testing.T) {
		sdkDir := filepath.Join("..", "..", "sdk")
		files := collectImports(t, sdkDir, true)
		for file, imps := range files {
			for _, imp := range imps {
				if isStdlibImport(imp) || strings.HasPrefix(imp, "github.com/king-ly01/lyon-sdk/") {
					continue
				}
				t.Errorf("sdk/%s imports forbidden external package %q", file, imp)
			}
		}
	})

	t.Run("core never imports gateway or plugins/websearch", func(t *testing.T) {
		files := collectImports(t, "core", true)
		for file, imps := range files {
			for _, imp := range imps {
				if imp == "github.com/king-ly01/lyon-core/internal/gateway" ||
					strings.HasPrefix(imp, "github.com/king-ly01/lyon-core/internal/gateway/") ||
					imp == "github.com/king-ly01/lyon-core/internal/plugins/websearch" ||
					strings.HasPrefix(imp, "github.com/king-ly01/lyon-core/internal/plugins/websearch/") {
					t.Errorf("runtime/internal/core/%s imports forbidden package %q", file, imp)
				}
			}
		}
	})

	t.Run("gateway non-test files never import plugins/websearch", func(t *testing.T) {
		files := collectImports(t, "gateway", false)
		for file, imps := range files {
			for _, imp := range imps {
				if imp == "github.com/king-ly01/lyon-core/internal/plugins/websearch" ||
					strings.HasPrefix(imp, "github.com/king-ly01/lyon-core/internal/plugins/websearch/") {
					t.Errorf("runtime/internal/gateway/%s imports forbidden package %q", file, imp)
				}
			}
		}
	})

	t.Run("plugins/mcpclient never imports plugins/websearch", func(t *testing.T) {
		files := collectImports(t, filepath.Join("plugins", "mcpclient"), true)
		for file, imps := range files {
			for _, imp := range imps {
				if imp == "github.com/king-ly01/lyon-core/internal/plugins/websearch" ||
					strings.HasPrefix(imp, "github.com/king-ly01/lyon-core/internal/plugins/websearch/") {
					t.Errorf("runtime/internal/plugins/mcpclient/%s imports forbidden package %q", file, imp)
				}
			}
		}
	})

	t.Run("pluginbus never imports gateway or plugins/websearch", func(t *testing.T) {
		files := collectImports(t, "pluginbus", true)
		for file, imps := range files {
			for _, imp := range imps {
				if imp == "github.com/king-ly01/lyon-core/internal/gateway" ||
					strings.HasPrefix(imp, "github.com/king-ly01/lyon-core/internal/gateway/") ||
					imp == "github.com/king-ly01/lyon-core/internal/plugins/websearch" ||
					strings.HasPrefix(imp, "github.com/king-ly01/lyon-core/internal/plugins/websearch/") {
					t.Errorf("runtime/internal/pluginbus/%s imports forbidden package %q", file, imp)
				}
			}
		}
	})
}
