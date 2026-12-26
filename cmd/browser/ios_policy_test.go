package main

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestNoCgoOutsideIOS enforces the repository-wide cgo policy: only
// cmd/browser/ios.go (build tag ios) may import "C". It walks every .go
// file in the repository regardless of build tags so a stray import "C"
// on any OS or architecture fails on every platform.
func TestNoCgoOutsideIOS(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found")
	}
	const allowed = "cmd/browser/ios.go"
	foundAllowed := false
	fset := token.NewFileSet()
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "testdata" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Errorf("parse %s: %v", rel, err)
			return nil
		}
		importsC := false
		for _, imp := range f.Imports {
			if v, err := strconv.Unquote(imp.Path.Value); err == nil && v == "C" {
				importsC = true
				break
			}
		}
		if importsC {
			if rel == allowed {
				foundAllowed = true
				raw, rerr := os.ReadFile(path)
				if rerr != nil || !strings.HasPrefix(string(raw), "//go:build ios\n") {
					t.Errorf("%s imports \"C\" but does not start with //go:build ios", rel)
				}
			} else {
				t.Errorf("%s imports \"C\" (only %s may import \"C\")", rel, allowed)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !foundAllowed {
		t.Errorf("expected %s to exist and import \"C\"", allowed)
	}
}

// TestIOSDepsClean verifies that GOOS=ios builds of cmd/browser (both
// arm64 device and amd64 simulator) never pull in macOS-only code
// (platform/darwin, purego, VideoToolbox, Seatbelt, Linux GPU/VA-API)
// and never compile any os.StartProcess call (no helper processes on
// iOS). It also confirms platform/android is linked as the iOS backend.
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
		if !seen["browser/platform/android"] {
			t.Errorf("ios/%s: cmd/browser did not import browser/platform/android", goarch)
		}
		if !seen["browser/internal/iosenv"] {
			t.Errorf("ios/%s: cmd/browser did not import browser/internal/iosenv", goarch)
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
