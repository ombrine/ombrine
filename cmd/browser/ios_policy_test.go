package main

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestIOSDepsClean verifies that GOOS=ios builds of cmd/browser (both
// arm64 device and amd64 simulator) never pull in macOS-only code
// (platform/darwin, purego, VideoToolbox, Seatbelt, Linux GPU/VA-API)
// and never compile any os.StartProcess call (no helper processes on
// iOS).
func TestIOSDepsClean(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found")
	}
	forbiddenPrefixes := []string{
		"github.com/ebitengine/purego",
		"browser/platform/darwin",
		"browser/media/codec/video/hw/vt",
		"browser/platform/vaapi",
		"browser/platform/gpu/gles",
	}
	isForbidden := func(imp string) bool {
		for _, p := range forbiddenPrefixes {
			if imp == p || strings.HasPrefix(imp, p+"/") {
				return true
			}
		}
		return false
	}
	for _, goarch := range []string{"arm64", "amd64"} {
		ctx := build.Default
		ctx.GOOS = "ios"
		ctx.GOARCH = goarch
		ctx.CgoEnabled = true
		seen := map[string]bool{}
		var walk func(path, from string)
		walk = func(path, from string) {
			if seen[path] {
				return
			}
			if isForbidden(path) {
				t.Errorf("ios/%s: cmd/browser imports forbidden package %s (via %s)", goarch, path, from)
				seen[path] = true
				return
			}
			if path != "browser" && !strings.HasPrefix(path, "browser/") {
				return
			}
			seen[path] = true
			relDir := strings.TrimPrefix(strings.TrimPrefix(path, "browser"), "/")
			dir := filepath.Join(root, filepath.FromSlash(relDir))
			pkg, err := ctx.ImportDir(dir, 0)
			if err != nil {
				t.Errorf("ios/%s: %s: %v", goarch, path, err)
				return
			}
			// Check every compiled Go and cgo file for os.StartProcess.
			allFiles := append(append([]string(nil), pkg.GoFiles...), pkg.CgoFiles...)
			for _, f := range allFiles {
				if usesStartProcess(t, filepath.Join(dir, f)) {
					t.Errorf("ios/%s: %s/%s calls os.StartProcess (no helper processes on iOS)", goarch, relDir, f)
				}
			}
			for _, imp := range pkg.Imports {
				walk(imp, path)
			}
		}
		walk("browser/cmd/browser", "")
		if len(seen) < 50 {
			t.Fatalf("ios/%s: only %d packages walked", goarch, len(seen))
		}
	}
}

func usesStartProcess(t *testing.T, path string) bool {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == "os" && sel.Sel.Name == "StartProcess" {
				found = true
				return false
			}
		}
		return true
	})
	return found
}
