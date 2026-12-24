package main

import (
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestBrowserHasNoUpdater: Ombrine has no updater (owner decision,
// 2026-12-24). The browser, as built for Linux, Windows and macOS, does
// not link the release signing code (internal/release) or the removed
// updater (internal/update), and no code it compiles (comments do not
// count) holds a string naming a project host outside internal/brand. The
// releases page URL, brand.ReleasesURL, may be shown as a plain link
// (about:version), but no file that uses it may also fetch anything.
func TestBrowserHasNoUpdater(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found")
	}
	forbidden := map[string]bool{"browser/internal/release": true, "browser/internal/update": true}
	// the project's own hosts: its domain, its GitHub repository (pages,
	// release downloads, API); filter lists and dictionaries hosted on
	// GitHub by others are not release hosts
	hosts := []string{"ombrine.org", "github.com/ombrine", "api.github.com/repos/ombrine", "ombrine.github.io"}
	linkUses := 0
	for _, goos := range []string{"linux", "windows", "darwin"} {
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH, ctx.CgoEnabled = goos, "amd64", false
		seen := map[string]bool{}
		var walk func(path, from string)
		walk = func(path, from string) {
			if seen[path] || (path != "browser" && !strings.HasPrefix(path, "browser/")) {
				return
			}
			seen[path] = true
			if forbidden[path] {
				t.Errorf("%s: the browser imports %s (via %s)", goos, path, from)
				return
			}
			relDir := strings.TrimPrefix(strings.TrimPrefix(path, "browser"), "/")
			dir := filepath.Join(root, filepath.FromSlash(relDir))
			pkg, err := ctx.ImportDir(dir, 0)
			if err != nil {
				t.Errorf("%s: %s: %v", goos, path, err)
				return
			}
			for _, f := range pkg.GoFiles {
				rel := filepath.ToSlash(filepath.Join(relDir, f))
				strs, usesLink, fetches := scanGoFile(t, filepath.Join(dir, f))
				if relDir != "internal/brand" {
					for _, s := range strs {
						for _, h := range hosts {
							if strings.Contains(s, h) {
								t.Errorf("%s: %s names the project host %q in code (use internal/brand)", goos, rel, h)
							}
						}
					}
				}
				if usesLink {
					linkUses++
					if len(fetches) > 0 {
						t.Errorf("%s: %s uses brand.ReleasesURL and also fetches (%s): it may only be a link", goos, rel, strings.Join(fetches, ", "))
					}
				}
			}
			for _, imp := range pkg.Imports {
				walk(imp, path)
			}
		}
		walk("browser/cmd/browser", "")
		if len(seen) < 50 {
			t.Fatalf("%s: only %d packages walked", goos, len(seen))
		}
	}
	if linkUses == 0 {
		t.Error("nothing links to brand.ReleasesURL (about:version should)")
	}
}

// scanGoFile returns the string literals of a Go file's code, whether it
// uses brand.ReleasesURL, and the network fetching calls it makes.
func scanGoFile(t *testing.T, path string) (strs []string, usesLink bool, fetches []string) {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	fetchPkgs := map[string]bool{"http": true, "netload": true, "net": true, "tls": true, "secfetch": true}
	fetchMethods := map[string]bool{"Fetch": true, "FetchStream": true, "RoundTrip": true, "DialContext": true, "NewLoader": true}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BasicLit:
			if n.Kind == token.STRING {
				if s, err := strconv.Unquote(n.Value); err == nil {
					strs = append(strs, s)
				}
			}
		case *ast.SelectorExpr:
			if id, ok := n.X.(*ast.Ident); ok && id.Name == "brand" && n.Sel.Name == "ReleasesURL" {
				usesLink = true
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				id, isPkg := sel.X.(*ast.Ident)
				switch {
				case isPkg && fetchPkgs[id.Name] && (strings.HasPrefix(sel.Sel.Name, "Get") || strings.HasPrefix(sel.Sel.Name, "Post") ||
					strings.HasPrefix(sel.Sel.Name, "NewRequest") || strings.HasPrefix(sel.Sel.Name, "Dial") || sel.Sel.Name == "NewLoader" || sel.Sel.Name == "NewTransport"):
					fetches = append(fetches, id.Name+"."+sel.Sel.Name)
				case fetchMethods[sel.Sel.Name]:
					fetches = append(fetches, "."+sel.Sel.Name)
				}
			}
		case *ast.CompositeLit:
			if sel, ok := n.Type.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Name == "netload" && sel.Sel.Name == "Request" {
					fetches = append(fetches, "netload.Request{}")
				}
			}
		}
		return true
	})
	return strs, usesLink, fetches
}
