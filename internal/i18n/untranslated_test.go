package i18n

import (
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// TestUntranslatedLiterals lists string literals in the UI packages that
// look like English shown to the user but are not messages (i18n.T,
// {{T}}), so the translation gap stays visible. testdata/untranslated.txt
// is the allowlist: the count of such literals per file. A file listed
// with 0 (fully translated) must stay at 0: new strings there need T and
// fr/es catalog entries. Other files only log when they grow. Regenerate
// the list after converting files:
//
//	go test ./internal/i18n -run TestUntranslatedLiterals -update
//
// The heuristic has false positives (CSS keywords, font names, sample
// values): mark a literal that is not UI text with a `// i18n:ignore`
// comment on its line.

var update = flag.Bool("update", false, "rewrite testdata/untranslated.txt")

// gapRoots are the UI directories checked; gapFiles narrows engine to its
// UI pages (the rest of engine is pipeline code with developer-facing
// errors).
var (
	gapRoots = []string{"ui", "tui", "engine"}
	gapFiles = regexp.MustCompile(`^engine/(settings_.*|internalpages.*|about.*|neterror|securedns_errpage|newtabpage|welcomepage|downloadspage|inspectpage|sitesettings|notifications_settings|contentblock_pages|membudget|crashpage|hangpage|vaultprompt|inspectcurl|settings_hwvideo|pdfview|pdfform|search|credits|xmldoc|contentblock|contentblock_threat|httpsonly|navui|i18n_names)\.go$`)
)

const allowFile = "testdata/untranslated.txt"

type gap struct {
	file string
	line int
	text string
}

func TestUntranslatedLiterals(t *testing.T) {
	root := repoRoot(t)
	var gaps []gap
	for _, r := range gapRoots {
		filepath.WalkDir(filepath.Join(root, r), func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if n := d.Name(); n == "testdata" || strings.HasPrefix(n, ".") || p != filepath.Join(root, r) && r == "engine" {
					return filepath.SkipDir // engine: top-level files only
				}
				return nil
			}
			if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, "engine/") && !gapFiles.MatchString(rel) {
				return nil
			}
			gaps = append(gaps, fileGaps(p, rel)...)
			return nil
		})
	}
	counts := map[string]int{}
	byFile := map[string][]gap{}
	for _, g := range gaps {
		counts[g.file]++
		byFile[g.file] = append(byFile[g.file], g)
	}
	if *update {
		var b strings.Builder
		b.WriteString("# Untranslated UI literals per file (TestUntranslatedLiterals; regenerate with -update).\n# A file at 0 must stay translated.\n")
		var files []string
		seen := map[string]bool{}
		for f := range counts {
			files = append(files, f)
			seen[f] = true
		}
		// keep converted files listed at 0 so they stay converted
		for f := range readAllow(t) {
			if !seen[f] {
				files = append(files, f)
			}
		}
		sort.Strings(files)
		for _, f := range files {
			fmt.Fprintf(&b, "%s %d\n", f, counts[f])
		}
		os.MkdirAll(filepath.Dir(allowFile), 0o755)
		if err := os.WriteFile(allowFile, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s: %d literals in %d files", allowFile, len(gaps), len(counts))
		return
	}
	allow := readAllow(t)
	grew := 0
	for f, n := range counts {
		a, listed := allow[f]
		switch {
		case listed && a == 0:
			var l []string
			for _, g := range byFile[f] {
				l = append(l, fmt.Sprintf("%s:%d: %q", g.file, g.line, g.text))
			}
			t.Errorf("%s is translated but has %d English literal(s); use i18n.T (and add fr/es catalog entries) or mark them // i18n:ignore:\n\t%s", f, n, strings.Join(l, "\n\t"))
		case !listed || n > a:
			grew += n - a
		}
	}
	t.Logf("%d untranslated UI literals in %d files (%d more than the allowlist)", len(gaps), len(counts), grew)
	if os.Getenv("I18N_GAPS") != "" { // list every literal
		for _, g := range gaps {
			t.Logf("%s:%d: %q", g.file, g.line, g.text)
		}
	}
	if testing.Verbose() {
		var files []string
		for f := range counts {
			files = append(files, f)
		}
		sort.Slice(files, func(i, j int) bool { return counts[files[i]] > counts[files[j]] })
		for i, f := range files {
			if i >= 30 {
				break
			}
			t.Logf("%5d %s", counts[f], f)
		}
	}
}

func readAllow(t *testing.T) map[string]int {
	m := map[string]int{}
	data, err := os.ReadFile(allowFile)
	if err != nil {
		return m
	}
	for _, line := range strings.Split(string(data), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f, n, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		c, err := strconv.Atoi(strings.TrimSpace(n))
		if err == nil {
			m[f] = c
		}
	}
	return m
}

// calls whose string arguments are never shown to users
var skipCallRe = regexp.MustCompile(`^(errors\.New|fmt\.Errorf|fmt\.Fprint.*|log\..*|panic|strings\..*|bytes\..*|regexp\..*|filepath\..*|path\..*|os\..*|strconv\..*|url\..*|.*\.(Get|Set|Del|Add|Has|Header|Error|Errorf|Fatal|Fatalf|Log|Logf|Debug|Debugf|Trace|Warn|Warnf|Printf|Println|Print|Getenv|Lookup|Query|QuerySelector|GetAttribute|SetAttribute|HasPrefix|HasSuffix|Contains|Span|Count|Inc|Mark|Event|Emit|Call|Invoke|Register|Handle|HandleFunc|ExecuteTemplate|Lookup)|i18n\..*|warn|debugf|logf|tracef|trace|metric|stat)$`)

var (
	wordRe   = regexp.MustCompile(`[A-Za-z]{2,}`)
	tagRe    = regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<!--.*?-->|\{\{.*?\}\}`)
	attrRe   = regexp.MustCompile(`\b(?:placeholder|title|aria-label|alt|label)="([^"{]*)"`)
	markupRe = regexp.MustCompile(`(?s)<[^>]*>`)
	identRe  = regexp.MustCompile(`^[A-Za-z0-9_.:/#@+\-]*$`)
	cssRe    = regexp.MustCompile(`[a-z-]+\s*:\s*[^;]+;`)
)

func fileGaps(path, rel string) []gap {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments|parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	ignore := map[int]bool{}
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, "i18n:ignore") {
				ignore[fset.Position(c.Pos()).Line] = true
			}
		}
	}
	skip := map[*ast.BasicLit]bool{}
	mark := func(e ast.Expr) {
		ast.Inspect(e, func(n ast.Node) bool {
			if b, ok := n.(*ast.BasicLit); ok {
				skip[b] = true
			}
			return true
		})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			mark(x.Path)
		case *ast.Field:
			if x.Tag != nil {
				mark(x.Tag)
			}
		case *ast.CaseClause:
			for _, e := range x.List {
				mark(e)
			}
		case *ast.BinaryExpr:
			if x.Op == token.EQL || x.Op == token.NEQ {
				mark(x.X)
				mark(x.Y)
			}
		case *ast.IndexExpr:
			mark(x.Index)
		case *ast.KeyValueExpr:
			if _, ok := x.Key.(*ast.BasicLit); ok {
				mark(x.Key) // map keys
			}
			if id, ok := x.Key.(*ast.Ident); ok && skipField(id.Name) {
				mark(x.Value)
			}
		case *ast.AssignStmt:
			for i, l := range x.Lhs {
				if sel, ok := l.(*ast.SelectorExpr); ok && skipField(sel.Sel.Name) && i < len(x.Rhs) {
					mark(x.Rhs[i])
				}
			}
		case *ast.CallExpr:
			if skipCallRe.MatchString(callName(x.Fun)) {
				for _, a := range x.Args {
					mark(a)
				}
			}
		}
		return true
	})
	var out []gap
	ast.Inspect(f, func(n ast.Node) bool {
		b, ok := n.(*ast.BasicLit)
		if !ok || b.Kind != token.STRING || skip[b] {
			return true
		}
		line := fset.Position(b.Pos()).Line
		if ignore[line] {
			return true
		}
		s, err := strconv.Unquote(b.Value)
		if err != nil {
			return true
		}
		for _, txt := range userTexts(s) {
			out = append(out, gap{rel, line, txt})
		}
		return true
	})
	return out
}

// skipField: struct fields and keys that hold identifiers, not UI text.
func skipField(name string) bool {
	switch name {
	case "Title", // SettingsSection.Title: the English key next to TitleMsg
		"ID", "id", "Key", "key", "Name", "name", "kind", "Kind", "Group", "Keywords", "URL", "url", "href", "Href", "icon", "Icon",
		"Value", "value", "V", "Type", "typ", "Op", "op", "action", "Action", "Mime", "MIME", "Scheme", "Lang", "lang", "Cmd", "cmd", "Path", "path", "accel", "Accel", "hint":
		return true
	}
	return false
}

func callName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return callName(x.X) + "." + x.Sel.Name
	case *ast.CallExpr:
		return callName(x.Fun)
	case *ast.IndexExpr:
		return callName(x.X)
	}
	return ""
}

// userTexts returns the parts of a literal that look like English UI
// text: the text nodes and labelling attributes of markup, or the whole
// literal when it reads like prose.
func userTexts(s string) []string {
	if len(s) < 2 || len(s) > 20000 {
		return nil
	}
	// translated template calls, and the halves of template actions split
	// across concatenated literals (`{{T "id" "src" "x" "` + v + `"}}`)
	s = tmplCall.ReplaceAllString(s, " ")
	if i, j := strings.LastIndex(s, "{{"), strings.LastIndex(s, "}}"); i >= 0 && j < i {
		s = s[:i]
	}
	if i, j := strings.Index(s, "}}"), strings.Index(s, "{{"); i >= 0 && (j < 0 || j > i) {
		s = s[i+2:]
	}
	if strings.ContainsAny(s, "<") && strings.Contains(s, ">") || strings.Contains(s, "{{") {
		var out []string
		for _, m := range attrRe.FindAllStringSubmatch(tagRe.ReplaceAllString(s, " "), -1) {
			if prose(m[1]) {
				out = append(out, m[1])
			}
		}
		text := markupRe.ReplaceAllString(tagRe.ReplaceAllString(s, "\x00"), "\x00")
		for _, run := range strings.Split(text, "\x00") {
			run = strings.TrimSpace(run)
			if prose(run) {
				out = append(out, run)
			}
		}
		return out
	}
	if prose(s) {
		return []string{s}
	}
	return nil
}

func prose(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 2 || !wordRe.MatchString(s) {
		return false
	}
	if strings.Contains(s, "=\"") || strings.HasPrefix(s, "<") || strings.HasPrefix(s, "\"") {
		return false // markup and template fragments
	}
	if strings.Contains(s, "://") || cssRe.MatchString(s) || strings.HasPrefix(s, "about:") && !strings.Contains(s, " ") {
		return false
	}
	words := strings.Fields(s)
	if len(words) == 1 {
		// one word: a capitalised English word ("Downloads"), not an
		// identifier, constant, key name or CSS keyword
		w := words[0]
		if !identRe.MatchString(w) || strings.ContainsAny(w, "_./:#@+") {
			return false
		}
		if w[0] < 'A' || w[0] > 'Z' || strings.ToUpper(w) == w {
			return false
		}
		for i := 1; i < len(w); i++ {
			if w[i] >= 'A' && w[i] <= 'Z' || w[i] >= '0' && w[i] <= '9' {
				return false // CamelCase identifiers, key names like F10
			}
		}
		return !keyName[w]
	}
	// several words: mostly letters, and at least two real words
	letters, n := 0, 0
	for _, w := range words {
		if wordRe.MatchString(w) {
			n++
		}
	}
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r == ' ' {
			letters++
		}
	}
	if n < 2 || float64(letters) < 0.6*float64(len([]rune(s))) {
		return false
	}
	// format strings and CSS-ish values with no lowercase prose
	return strings.ContainsAny(s, "abcdefghijklmnopqrstuvwxyz")
}

var keyName = map[string]bool{
	"Enter": true, "Escape": true, "Tab": true, "Shift": true, "Control": true, "Alt": true, "Meta": true, "Backspace": true,
	"Delete": true, "Home": true, "End": true, "Insert": true, "Space": true, "Arial": true, "Helvetica": true, "Inter": true,
	"Roboto": true, "Segoe": true, "Ombrine": true, "Chromium": true, "Chrome": true, "Firefox": true, "Safari": true, "Linux": true,
	"Windows": true, "Android": true, "Bearer": true, "Basic": true, "Digest": true, "None": true, "Lax": true, "Strict": true,
}
