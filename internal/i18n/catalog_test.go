package i18n

import (
	"encoding/json"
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
	"sync"
	"testing"
)

// The catalog tests scan the repository's UI packages for messages:
// i18n.T / i18n.TL / i18n.M calls in Go, and {{T "id" "src" ...}} in
// templates held in Go string literals. Every message must have a
// current fr and es translation with the same placeholders.

// scanRoots are the directories (relative to the repository root) that
// hold user-facing strings.
var scanRoots = []string{"ui", "engine", "tui", "platform", "cmd/browser", "internal/i18n", "internal/androidenv"}

type srcMsg struct {
	ID, Src string
	Pos     string
}

var (
	scanOnce sync.Once
	scanMsgs map[string]srcMsg
	scanErrs []string
	scanAll  []srcMsg
)

var tmplCall = regexp.MustCompile(`\{\{-?\s*T\s+("(?:[^"\\]|\\.)*")\s+("(?:[^"\\]|\\.)*")`)

var idRe = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)+$`)

func repoRoot(t testing.TB) string {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Skip("repository root not found")
	}
	return root
}

func scanSources(t testing.TB) (map[string]srcMsg, []string) {
	scanOnce.Do(func() {
		root := repoRoot(t)
		scanMsgs = map[string]srcMsg{}
		add := func(m srcMsg) {
			scanAll = append(scanAll, m)
			if !idRe.MatchString(m.ID) {
				scanErrs = append(scanErrs, m.Pos+": bad message id "+strconv.Quote(m.ID))
			}
			if old, ok := scanMsgs[m.ID]; ok {
				if old.Src != m.Src {
					scanErrs = append(scanErrs, m.Pos+": id "+m.ID+" has another source at "+old.Pos+": "+strconv.Quote(old.Src)+" vs "+strconv.Quote(m.Src))
				}
				return
			}
			scanMsgs[m.ID] = m
		}
		for _, r := range scanRoots {
			dir := filepath.Join(root, r)
			filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil
				}
				if d.IsDir() {
					if n := d.Name(); n == "testdata" || strings.HasPrefix(n, ".") {
						return filepath.SkipDir
					}
					return nil
				}
				if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
					return nil
				}
				rel, _ := filepath.Rel(root, p)
				scanFile(p, filepath.ToSlash(rel), add, func(e string) { scanErrs = append(scanErrs, e) })
				return nil
			})
		}
	})
	return scanMsgs, scanErrs
}

func scanFile(path, rel string, add func(srcMsg), fail func(string)) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
	if err != nil {
		return // a file being edited; the build catches real errors
	}
	inI18n := f.Name.Name == "i18n"
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			name := ""
			switch fn := x.Fun.(type) {
			case *ast.SelectorExpr:
				if id, ok := fn.X.(*ast.Ident); ok && id.Name == "i18n" {
					name = fn.Sel.Name
				}
			case *ast.Ident:
				if inI18n {
					name = fn.Name
				}
			}
			first := 0
			switch name {
			case "T", "M":
			case "TL":
				first = 1
			default:
				return true
			}
			if inI18n {
				// the package's own wrappers pass variables through
				if len(x.Args) < first+2 {
					return true
				}
				if _, ok := x.Args[first].(*ast.BasicLit); !ok {
					return true
				}
			}
			pos := fset.Position(x.Pos())
			where := rel + ":" + strconv.Itoa(pos.Line)
			if len(x.Args) < first+2 {
				return true
			}
			id, ok1 := strLit(x.Args[first])
			src, ok2 := strLit(x.Args[first+1])
			if !ok1 || !ok2 {
				fail(where + ": i18n." + name + " needs string literals for the id and source")
				return true
			}
			add(srcMsg{ID: id, Src: src, Pos: where})
		case *ast.BasicLit:
			if x.Kind != token.STRING || !strings.Contains(x.Value, "{{") {
				return true
			}
			s, err := strconv.Unquote(x.Value)
			if err != nil {
				return true
			}
			pos := fset.Position(x.Pos())
			for _, m := range tmplCall.FindAllStringSubmatchIndex(s, -1) {
				id, err1 := strconv.Unquote(s[m[2]:m[3]])
				src, err2 := strconv.Unquote(s[m[4]:m[5]])
				line := pos.Line + strings.Count(s[:m[0]], "\n")
				where := rel + ":" + strconv.Itoa(line)
				if err1 != nil || err2 != nil {
					fail(where + ": bad {{T}} quoting")
					continue
				}
				add(srcMsg{ID: id, Src: src, Pos: where})
			}
		}
		return true
	})
}

// strLit returns the value of a string literal or a concatenation of
// string literals.
func strLit(e ast.Expr) (string, bool) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind != token.STRING {
			return "", false
		}
		s, err := strconv.Unquote(x.Value)
		return s, err == nil
	case *ast.BinaryExpr:
		if x.Op != token.ADD {
			return "", false
		}
		a, ok1 := strLit(x.X)
		b, ok2 := strLit(x.Y)
		return a + b, ok1 && ok2
	case *ast.ParenExpr:
		return strLit(x.X)
	}
	return "", false
}

func TestCatalogSourceScan(t *testing.T) {
	msgs, errs := scanSources(t)
	for _, e := range errs {
		t.Error(e)
	}
	if len(msgs) == 0 {
		t.Fatal("no messages found")
	}
	for _, m := range msgs {
		if len(m.Src) > maxMessage {
			t.Errorf("%s: %s: source too long", m.Pos, m.ID)
		}
		for _, name := range Placeholders(m.Src) {
			if keys := PluralKeys(m.Src, name); keys != nil && !contains(keys, "other") {
				t.Errorf("%s: %s: plural {%s} has no \"other\" branch", m.Pos, m.ID, name)
			}
		}
	}
	t.Logf("%d messages in the source", len(msgs))
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = append([]string(nil), a...), append([]string(nil), b...)
	sort.Strings(a)
	sort.Strings(b)
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// reviewedLangs must be complete: a missing translation fails the test.
// The machine-translated languages only report what they miss (the
// strings added after their last translation pass); everything else
// (placeholders, plural branches, stale or unused entries) is checked for
// all of them.
var reviewedLangs = map[Lang]bool{French: true, Spanish: true}

func translatedLangs() []Lang {
	var out []Lang
	for _, l := range Languages {
		if l != English {
			out = append(out, l)
		}
	}
	return out
}

// TestCatalogComplete: every message has a current translation in each
// language, with the source's placeholders and the language's plural
// branches, and the catalogs hold nothing else.
func TestCatalogComplete(t *testing.T) {
	msgs, _ := scanSources(t)
	for _, l := range translatedLangs() {
		entries, errs := Catalog(l)
		for _, e := range errs {
			t.Errorf("%s: %s", l, e)
		}
		var missing, stale []string
		for id, m := range msgs {
			e, ok := entries[id]
			switch {
			case !ok:
				missing = append(missing, m.Pos+": "+id+" "+strconv.Quote(m.Src))
				continue
			case e.Src != m.Src:
				stale = append(stale, e.File+": "+id+": source is now "+strconv.Quote(m.Src)+" (catalog has "+strconv.Quote(e.Src)+")")
				continue
			}
			if ps, pt := Placeholders(m.Src), Placeholders(e.Text); !sameSet(ps, pt) {
				t.Errorf("%s: %s: placeholders %v, translation has %v", e.File, id, ps, pt)
			}
			for _, name := range Placeholders(m.Src) {
				if PluralKeys(m.Src, name) == nil {
					continue
				}
				keys := PluralKeys(e.Text, name)
				for _, c := range RequiredPluralCategories(l) {
					if !contains(keys, string(c)) && !(c == One && contains(keys, "=1")) {
						t.Errorf("%s: %s: plural {%s} needs %v branches, has %v", e.File, id, name, RequiredPluralCategories(l), keys)
						break
					}
				}
				for _, k := range keys {
					if !strings.HasPrefix(k, "=") && !contains(categoryNames(PluralCategories(l)), k) {
						t.Errorf("%s: %s: plural {%s} has branch %q, which %s never selects", e.File, id, name, k, l)
					}
				}
			}
			if strings.Contains(e.Text, "\u00a0\u00a0") || strings.HasPrefix(e.Text, " ") != strings.HasPrefix(m.Src, " ") ||
				strings.HasSuffix(e.Text, " ") != strings.HasSuffix(m.Src, " ") {
				t.Errorf("%s: %s: leading/trailing spaces differ from the source", e.File, id)
			}
		}
		var extra []string
		for id, e := range entries {
			if _, ok := msgs[id]; !ok && !strings.HasPrefix(id, "common.") { // shared words may wait for a user
				extra = append(extra, e.File+": "+id)
			}
		}
		sort.Strings(missing)
		sort.Strings(stale)
		sort.Strings(extra)
		report := func(what string, l2 []string) {
			if len(l2) == 0 {
				return
			}
			const show = 40
			n := len(l2)
			if n > show {
				l2 = append(l2[:show:show], "…")
			}
			t.Errorf("%s: %d %s:\n\t%s", l, n, what, strings.Join(l2, "\n\t"))
		}
		if reviewedLangs[l] {
			report("messages without a translation", missing)
		} else if len(missing) > 0 {
			t.Logf("%s (machine translated): %d of %d messages without a translation (English is shown); first: %v", l, len(missing), len(msgs), missing[:min(len(missing), 5)])
		}
		report("stale translations (the English source changed)", stale)
		report("catalog entries no source uses", extra)
	}
}

// TestCatalogFiles: the catalog files parse, hold only known languages'
// keys, and every entry has its English source.
func TestCatalogFiles(t *testing.T) {
	for _, l := range translatedLangs() {
		dir := "locales/" + string(l)
		files, err := fs.ReadDir(localeFS, dir)
		if err != nil {
			if reviewedLangs[l] {
				t.Error(err)
			}
			continue
		}
		for _, f := range files {
			data, _ := fs.ReadFile(localeFS, dir+"/"+f.Name())
			raw := map[string]map[string]string{}
			if err := json.Unmarshal(data, &raw); err != nil {
				t.Errorf("%s/%s: %v", dir, f.Name(), err)
				continue
			}
			for id, e := range raw {
				for k := range e {
					if k != "en" && k != string(l) && k != "note" {
						t.Errorf("%s/%s: %s: unexpected key %q", dir, f.Name(), id, k)
					}
				}
				if e["en"] == "" || e[string(l)] == "" {
					t.Errorf("%s/%s: %s: needs \"en\" and %q", dir, f.Name(), id, l)
				}
			}
		}
	}
}

func categoryNames(cs []Category) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = string(c)
	}
	return out
}

// TestCatalogTranslationFixes verifies that every supported UI language
// translates the phone private-tab messages and keeps the "User agent"
// label consistent between about:version and about:settings.
func TestCatalogTranslationFixes(t *testing.T) {
	phonePrivate := []struct{ id, src string }{
		{"spellcheck.open_link_private_tab", "Open link in private tab"},
		{"tabswitcher.close_private", "Close private tabs"},
		{"tabswitcher.private_card", "Private tab"},
	}
	for _, l := range translatedLangs() {
		for _, m := range phonePrivate {
			if !Has(l, m.id, m.src) {
				t.Errorf("%s: missing translation for %s (%q)", l, m.id, m.src)
				continue
			}
			if got := TL(l, m.id, m.src); got == m.src {
				t.Errorf("%s: %s is still English (%q)", l, m.id, got)
			}
		}
		uaVersion := TL(l, "aboutversion.user_agent", "User agent")
		uaSettings := TL(l, "settings.about.ua", "User agent")
		if uaVersion != uaSettings {
			t.Errorf("%s: aboutversion.user_agent = %q, settings.about.ua = %q", l, uaVersion, uaSettings)
		}
	}
	if got := TL(French, "aboutversion.user_agent", "User agent"); got != "Agent utilisateur" {
		t.Errorf("fr aboutversion.user_agent = %q, want %q", got, "Agent utilisateur")
	}
	if got := TL(Spanish, "aboutversion.user_agent", "User agent"); got != "Agente de usuario" {
		t.Errorf("es aboutversion.user_agent = %q, want %q", got, "Agente de usuario")
	}
}
