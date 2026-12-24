//go:build linux

package oracle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/a11y"
	"browser/dom"
	"browser/engine"
)

// Accessibility comparison (cmd/oracle -a11y): every corpus page (and
// extra URLs) is loaded in Chromium and in our engine; Chromium's tree
// comes from Accessibility.getFullAXTree, ours from a11y/axtree. Nodes are
// matched by the DOM node they belong to (DOM path), and roles and names
// of the nodes Chromium exposes are compared. This is a coverage report,
// not a pass/fail test: Chromium's tree has internal quirks (UA shadow
// content, inline text boxes) that are skipped or reported separately.

const a11yWidth = 800

// A11yOptions configure RunA11y.
type A11yOptions struct {
	Corpus  string
	Filter  *regexp.Regexp
	URLs    []string // extra pages (real sites)
	Chrome  string
	TmpRoot string
	Workers int
	Log     io.Writer
}

// A11yPage is the comparison of one page.
type A11yPage struct {
	Name      string         `json:"name"`
	Error     string         `json:"error,omitempty"`
	Semantic  int            `json:"semantic"`      // Chromium's exposed nodes other than generic/StaticText/LineBreak
	RoleOK    int            `json:"role_ok"`       // ... whose role we match
	NameOK    int            `json:"name_ok"`       // ... whose role and name we match
	Missing   int            `json:"missing"`       // ... that we do not expose
	Generic   int            `json:"generic"`       // Chromium generic nodes
	GenericOK int            `json:"generic_ok"`    // ... we expose as generic too
	Text      int            `json:"text"`          // Chromium StaticText nodes
	TextOK    int            `json:"text_ok"`       // ... we expose with the same text
	Extra     int            `json:"extra"`         // semantic nodes we expose that Chromium does not
	ExtraGen  int            `json:"extra_generic"` // generic nodes we expose that Chromium does not
	Mismatch  []A11yMismatch `json:"mismatch,omitempty"`
}

// A11yMismatch is one differing node.
type A11yMismatch struct {
	Path    string `json:"path"`
	Tag     string `json:"tag"`
	RefRole string `json:"ref_role"`
	RefName string `json:"ref_name"`
	Role    string `json:"role"`
	Name    string `json:"name"`
}

// A11yReport is the whole comparison.
type A11yReport struct {
	Pages []A11yPage `json:"pages"`
	Total A11yPage   `json:"total"`
	// RoleConfusion counts "ref -> ours" role pairs over all pages.
	RoleConfusion map[string]int `json:"role_confusion"`
}

// RunA11y runs the accessibility comparison.
func RunA11y(ctx context.Context, opts A11yOptions) (*A11yReport, error) {
	HideScrollbars()
	if opts.Workers <= 0 {
		opts.Workers = 4
	}
	var pages []struct{ name, url string }
	srv := NewServer(opts.Corpus)
	defer srv.Close()
	if opts.Corpus != "" {
		cases, err := LoadCorpus(opts.Corpus)
		if err != nil {
			return nil, err
		}
		for _, c := range cases {
			if opts.Filter != nil && !opts.Filter.MatchString(c.Name) {
				continue
			}
			if c.Spec.Kind == "interact" {
				continue
			}
			srv.AddCase(c)
			pages = append(pages, struct{ name, url string }{c.Name, srv.URL(c)})
		}
	}
	for _, u := range opts.URLs {
		pages = append(pages, struct{ name, url string }{u, u})
	}
	exe := opts.Chrome
	if exe == "" {
		exe = FindChromium()
	}
	ch, err := LaunchChrome(exe, opts.TmpRoot)
	if err != nil {
		return nil, err
	}
	defer ch.Close()
	rep := &A11yReport{Pages: make([]A11yPage, len(pages)), RoleConfusion: map[string]int{}}
	var mu sync.Mutex
	parallel(len(pages), opts.Workers, func(i int) {
		pg := pages[i]
		res := A11yPage{Name: pg.name}
		ref, err := chromeAXPage(ctx, ch, pg.url)
		if err != nil {
			res.Error = "chromium: " + err.Error()
			rep.Pages[i] = res
			return
		}
		ours, err := OursAXTree(ctx, pg.url)
		if err != nil {
			res.Error = "ours: " + err.Error()
			rep.Pages[i] = res
			return
		}
		conf := map[string]int{}
		compareAX(&res, ref, ours, conf)
		mu.Lock()
		for k, v := range conf {
			rep.RoleConfusion[k] += v
		}
		mu.Unlock()
		rep.Pages[i] = res
		if opts.Log != nil {
			fmt.Fprintf(opts.Log, "a11y: %s: roles %d/%d names %d/%d text %d/%d\n", pg.name, res.RoleOK, res.Semantic,
				res.NameOK, res.Semantic, res.TextOK, res.Text)
		}
	})
	for _, p := range rep.Pages {
		t := &rep.Total
		t.Semantic += p.Semantic
		t.RoleOK += p.RoleOK
		t.NameOK += p.NameOK
		t.Missing += p.Missing
		t.Generic += p.Generic
		t.GenericOK += p.GenericOK
		t.Text += p.Text
		t.TextOK += p.TextOK
		t.Extra += p.Extra
		t.ExtraGen += p.ExtraGen
	}
	rep.Total.Name = "total"
	return rep, nil
}

func chromeAXPage(ctx context.Context, ch *Chrome, url string) ([]AXEntry, error) {
	tctx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	tab, err := ch.NewTab(tctx, a11yWidth, DefaultHeight)
	if err != nil {
		return nil, err
	}
	defer tab.Close()
	if err := tab.Navigate(tctx, url); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		v, err := tab.Eval(tctx, "document.readyState")
		if err == nil && string(v) == `"complete"` {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	time.Sleep(400 * time.Millisecond)
	return ChromeAXTree(tctx, tab)
}

// OursAXTree loads url in our engine and returns its accessibility tree
// keyed by DOM path.
func OursAXTree(ctx context.Context, url string) (out []AXEntry, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("panic: %v", r)
		}
	}()
	ep := newEnginePage(a11yWidth)
	defer ep.p.Close()
	ep.p.Navigate(url)
	ictx, ic := context.WithTimeout(ctx, 15*time.Second)
	ep.p.WaitIdle(ictx)
	ic()
	time.Sleep(200 * time.Millisecond)
	dctx, dc := context.WithTimeout(ctx, 30*time.Second)
	defer dc()
	ok := ep.p.Do(dctx, func(d *engine.Doc) {
		t := d.BuildA11yTree()
		top := d.Document()
		if t == nil || top == nil {
			return
		}
		t.Walk(func(n *a11y.Node, dn *dom.Node, depth int) bool {
			if dn == nil {
				return true
			}
			p, ok := domPath(dn, &top.Node)
			if !ok {
				return true
			}
			tag := ""
			switch dn.Type {
			case dom.ElementNode:
				tag = dn.LocalName
			case dom.TextNode:
				tag = "#text"
			}
			out = append(out, AXEntry{Path: p, Tag: tag, Role: n.Role.String(), Name: n.Name, Depth: depth})
			return true
		})
	})
	if !ok {
		return nil, fmt.Errorf("timed out")
	}
	return out, nil
}

// domPath is the path of n from the top-level document top: child
// indexes over all child nodes, "s0" for a shadow root. Frames are not
// compared (Chromium's side marks their nodes "/#" and skips them), so ok
// is false for nodes of any other document: a frame's document is a
// separate tree whose document node has no parent, and its paths would
// otherwise collide with the main document's.
func domPath(n, top *dom.Node) (string, bool) {
	var parts []string
	for x, i := n, 0; x != nil && i < 4096; i++ {
		if x.Type == dom.DocumentNode {
			if x != top {
				return "", false
			}
			break
		}
		p := x.Parent
		if p == nil {
			if x.IsShadowRoot() {
				host := x.ShadowHost()
				if host == nil {
					return "", false
				}
				parts = append(parts, "s0")
				x = host
				continue
			}
			return "", false
		}
		// DOM.getDocument leaves whitespace-only text nodes out
		idx := 0
		for c := p.FirstChild; c != nil && c != x; c = c.NextSibling {
			if c.Type == dom.TextNode && strings.TrimLeft(c.Data, " \t\n\r\f") == "" {
				continue
			}
			idx++
		}
		parts = append(parts, strconv.Itoa(idx))
		x = p
	}
	var sb strings.Builder
	for i := len(parts) - 1; i >= 0; i-- {
		sb.WriteByte('/')
		sb.WriteString(parts[i])
	}
	return sb.String(), true
}

func normName(s string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(s, "\u00a0", " ")), " ")
}

// compareAX fills res from the two trees.
func compareAX(res *A11yPage, ref, ours []AXEntry, conf map[string]int) {
	ourBy := map[string]AXEntry{}
	shadowHosts := map[string]bool{}
	for _, o := range ours {
		ourBy[o.Path] = o
		if i := strings.Index(o.Path, "/s"); i >= 0 {
			shadowHosts[o.Path[:i]] = true
		}
	}
	refBy := map[string]bool{}
	for _, r := range ref {
		if r.Ignored || r.Role == "none" || r.Role == "Ignored" {
			continue
		}
		if i := strings.Index(r.Path, "/s"); i >= 0 && !shadowHosts[r.Path[:i]] {
			continue // user-agent shadow content
		}
		if strings.Contains(r.Path, "/#") {
			continue
		}
		refBy[r.Path] = true
		o, have := ourBy[r.Path]
		switch r.Role {
		case "RootWebArea":
			continue
		case "generic":
			res.Generic++
			if have && o.Role == "generic" {
				res.GenericOK++
			} else if len(res.Mismatch) < 400 {
				res.Mismatch = append(res.Mismatch, A11yMismatch{r.Path, r.Tag, r.Role, r.Name, o.Role, o.Name})
			}
			continue
		case "StaticText", "InlineTextBox":
			res.Text++
			if have && o.Role == "StaticText" && normName(o.Name) == normName(r.Name) {
				res.TextOK++
			} else if len(res.Mismatch) < 400 {
				res.Mismatch = append(res.Mismatch, A11yMismatch{r.Path, r.Tag, r.Role, r.Name, o.Role, o.Name})
			}
			continue
		case "LineBreak":
			continue
		}
		res.Semantic++
		if !have {
			res.Missing++
			conf[r.Role+" -> (missing)"]++
			if len(res.Mismatch) < 400 {
				res.Mismatch = append(res.Mismatch, A11yMismatch{r.Path, r.Tag, r.Role, r.Name, "", ""})
			}
			continue
		}
		if o.Role != r.Role {
			conf[r.Role+" -> "+o.Role]++
			if len(res.Mismatch) < 400 {
				res.Mismatch = append(res.Mismatch, A11yMismatch{r.Path, r.Tag, r.Role, r.Name, o.Role, o.Name})
			}
			continue
		}
		res.RoleOK++
		if normName(o.Name) == normName(r.Name) {
			res.NameOK++
		} else if len(res.Mismatch) < 400 {
			res.Mismatch = append(res.Mismatch, A11yMismatch{r.Path, r.Tag, r.Role, r.Name, o.Role, o.Name})
		}
	}
	for _, o := range ours {
		if strings.Contains(o.Path, "/#") {
			continue
		}
		switch o.Role {
		case "generic":
			if !refBy[o.Path] {
				res.ExtraGen++
				if len(res.Mismatch) < 400 {
					res.Mismatch = append(res.Mismatch, A11yMismatch{o.Path, o.Tag, "", "", o.Role, o.Name})
				}
			}
			continue
		case "StaticText", "LineBreak", "RootWebArea", "ListMarker", "MenuListPopup":
			continue
		}
		if !refBy[o.Path] {
			res.Extra++
			conf["(not exposed) -> "+o.Role]++
			if len(res.Mismatch) < 400 {
				res.Mismatch = append(res.Mismatch, A11yMismatch{o.Path, o.Tag, "", "", o.Role, o.Name})
			}
		}
	}
}

func pct(a, b int) string {
	if b == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f%%", 100*float64(a)/float64(b))
}

// WriteText prints the report.
func (r *A11yReport) WriteText(w io.Writer, verbose bool) {
	t := r.Total
	fmt.Fprintf(w, "a11y vs Chromium over %d pages:\n", len(r.Pages))
	fmt.Fprintf(w, "  semantic nodes: %d, role match %d (%s), role+name match %d (%s), missing %d, extra %d\n",
		t.Semantic, t.RoleOK, pct(t.RoleOK, t.Semantic), t.NameOK, pct(t.NameOK, t.Semantic), t.Missing, t.Extra)
	fmt.Fprintf(w, "  generic: %d/%d (%s), extra generic %d   StaticText: %d/%d (%s)\n", t.GenericOK, t.Generic,
		pct(t.GenericOK, t.Generic), t.ExtraGen, t.TextOK, t.Text, pct(t.TextOK, t.Text))
	type kv struct {
		k string
		v int
	}
	var conf []kv
	for k, v := range r.RoleConfusion {
		conf = append(conf, kv{k, v})
	}
	sort.Slice(conf, func(i, j int) bool { return conf[i].v > conf[j].v || conf[i].v == conf[j].v && conf[i].k < conf[j].k })
	fmt.Fprintln(w, "  top role differences (Chromium -> ours):")
	for i, c := range conf {
		if i >= 40 {
			break
		}
		fmt.Fprintf(w, "    %5d  %s\n", c.v, c.k)
	}
	for _, p := range r.Pages {
		if p.Error != "" {
			fmt.Fprintf(w, "  %s: ERROR %s\n", p.Name, p.Error)
			continue
		}
		if verbose || p.NameOK < p.Semantic {
			fmt.Fprintf(w, "  %s: roles %d/%d names %d/%d generic %d/%d text %d/%d extra %d\n", p.Name, p.RoleOK, p.Semantic,
				p.NameOK, p.Semantic, p.GenericOK, p.Generic, p.TextOK, p.Text, p.Extra)
			if verbose {
				for _, m := range p.Mismatch {
					fmt.Fprintf(w, "      %s <%s> chromium %s %q, ours %s %q\n", m.Path, m.Tag, m.RefRole, m.RefName, m.Role, m.Name)
				}
			}
		}
	}
}

// WriteJSON writes the report as JSON.
func (r *A11yReport) WriteJSON(path string) error {
	b, err := json.MarshalIndent(r, "", " ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
