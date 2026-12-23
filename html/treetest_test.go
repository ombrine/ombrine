package html

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"browser/dom"
)

// html5lib tree-construction test format support.

type treeTest struct {
	file, data, fragment, want string
	scripting                  int // 0 both, 1 on, -1 off
	line                       int
}

func parseDatFile(path string) ([]treeTest, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var tests []treeTest
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	var cur *treeTest
	section := ""
	var data, doc, frag []string
	lineNo := 0
	flush := func() {
		if cur == nil {
			return
		}
		cur.data = strings.Join(data, "\n")
		// trailing empty line separates tests
		for len(doc) > 0 && doc[len(doc)-1] == "" {
			doc = doc[:len(doc)-1]
		}
		cur.want = strings.Join(doc, "\n")
		if len(frag) > 0 {
			cur.fragment = frag[0]
		}
		tests = append(tests, *cur)
		cur = nil
		data, doc, frag = nil, nil, nil
	}
	for sc.Scan() {
		lineNo++
		line := sc.Text()
		if line == "#data" && section != "#data" {
			flush()
			cur = &treeTest{file: filepath.Base(path), line: lineNo}
			section = "#data"
			continue
		}
		if cur == nil {
			continue
		}
		switch line {
		case "#errors", "#new-errors", "#document-fragment", "#document", "#description":
			section = line
			continue
		case "#script-off":
			cur.scripting = -1
			continue
		case "#script-on":
			cur.scripting = 1
			continue
		}
		switch section {
		case "#data":
			data = append(data, line)
		case "#document":
			doc = append(doc, line)
		case "#document-fragment":
			if line != "" {
				frag = append(frag, line)
			}
		}
	}
	flush()
	return tests, sc.Err()
}

func attrNameString(a dom.Attr) string {
	switch a.Namespace {
	case dom.NamespaceXLink:
		return "xlink " + a.Name
	case dom.NamespaceXML:
		return "xml " + a.Name
	case dom.NamespaceXMLNS:
		return "xmlns " + a.Name
	}
	return a.QualifiedName()
}

func dumpTree(sb *strings.Builder, n *dom.Node, depth int) {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		dumpNode(sb, c, depth)
	}
}

func dumpNode(sb *strings.Builder, c *dom.Node, depth int) {
	indent := "| " + strings.Repeat("  ", depth)
	switch c.Type {
	case dom.ElementNode:
		name := c.LocalName
		switch c.Namespace {
		case dom.NamespaceSVG:
			name = "svg " + name
		case dom.NamespaceMathML:
			name = "math " + name
		}
		sb.WriteString(indent + "<" + name + ">\n")
		attrs := append([]dom.Attr(nil), c.Attrs...)
		sort.Slice(attrs, func(i, j int) bool { return attrNameString(attrs[i]) < attrNameString(attrs[j]) })
		for _, a := range attrs {
			sb.WriteString(indent + "  " + attrNameString(a) + "=\"" + a.Value + "\"\n")
		}
		if c.TemplateContent != nil {
			sb.WriteString(indent + "  content\n")
			dumpTree(sb, c.TemplateContent, depth+2)
		}
		dumpTree(sb, c, depth+1)
	case dom.TextNode, dom.CDATASectionNode:
		sb.WriteString(indent + "\"" + c.Data + "\"\n")
	case dom.CommentNode:
		sb.WriteString(indent + "<!-- " + c.Data + " -->\n")
	case dom.ProcessingInstructionNode:
		sb.WriteString(indent + "<?" + c.Target + " " + c.Data + "?>\n")
	case dom.DocumentTypeNode:
		if c.PublicID != "" || c.SystemID != "" {
			sb.WriteString(fmt.Sprintf("%s<!DOCTYPE %s \"%s\" \"%s\">\n", indent, c.Name, c.PublicID, c.SystemID))
		} else {
			sb.WriteString(indent + "<!DOCTYPE " + c.Name + ">\n")
		}
	}
}

// runTreeTest returns the produced dump.
func runTreeTest(tt treeTest, scripting bool, opts ParseOptions) string {
	opts.ScriptingEnabled = scripting
	var sb strings.Builder
	if tt.fragment != "" {
		ns, local := dom.NamespaceHTML, tt.fragment
		if strings.HasPrefix(local, "svg ") {
			ns, local = dom.NamespaceSVG, local[4:]
		} else if strings.HasPrefix(local, "math ") {
			ns, local = dom.NamespaceMathML, local[5:]
		}
		doc := dom.NewDocument()
		doc.ScriptingEnabled = scripting
		ctx := doc.NewElement(ns, local)
		nodes := ParseFragmentString(tt.data, ctx, opts)
		for _, n := range nodes {
			dumpNode(&sb, n, 0)
		}
	} else if strings.HasPrefix(tt.file, "scripted_") {
		var p *Parser
		opts.OnScript = fakeScriptRunner(&p)
		p = NewParser(opts)
		p.Write(tt.data)
		p.Close()
		dumpTree(&sb, &p.Document().Node, 0)
	} else {
		doc := ParseString(tt.data, opts)
		dumpTree(&sb, &doc.Node, 0)
	}
	return strings.TrimRight(sb.String(), "\n")
}

type treeResult struct {
	total, pass int
	failures    []string
}

func runTreeTests(t *testing.T, tests []treeTest, opts ParseOptions, verbose bool) treeResult {
	var r treeResult
	for _, tt := range tests {
		modes := []bool{false, true}
		switch tt.scripting {
		case 1:
			modes = []bool{true}
		case -1:
			modes = []bool{false}
		}
		for _, sc := range modes {
			r.total++
			got := func() (s string) {
				defer func() {
					if e := recover(); e != nil {
						s = fmt.Sprintf("PANIC: %v", e)
					}
				}()
				return runTreeTest(tt, sc, opts)
			}()
			if got == tt.want {
				r.pass++
				continue
			}
			msg := fmt.Sprintf("%s:%d (scripting=%v, fragment=%q)\n--- input:\n%s\n--- want:\n%s\n--- got:\n%s\n",
				tt.file, tt.line, sc, tt.fragment, tt.data, tt.want, got)
			r.failures = append(r.failures, msg)
		}
	}
	return r
}

// TestTreeConstructionEmbedded runs the hand-written cases in testdata/tree.
func TestTreeConstructionEmbedded(t *testing.T) {
	files, _ := filepath.Glob("testdata/tree/*.dat")
	if len(files) == 0 {
		t.Fatal("no embedded tree-construction tests")
	}
	for _, f := range files {
		tests, err := parseDatFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r := runTreeTests(t, tests, ParseOptions{}, true)
		for _, m := range r.failures {
			t.Error(m)
		}
		t.Logf("%s: %d/%d passed", filepath.Base(f), r.pass, r.total)
	}
}

// TestHTML5LibTreeConstruction runs an external html5lib/WPT
// tree-construction directory given by $HTML5LIB_TREE (skipped otherwise).
// It reports pass rates for the default (spec) configuration and for the
// legacy stripping policy (StripControlChars).
func TestHTML5LibTreeConstruction(t *testing.T) {
	dir := os.Getenv("HTML5LIB_TREE")
	if dir == "" {
		t.Skip("set HTML5LIB_TREE to a tree-construction directory")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.dat"))
	var all []treeTest
	for _, f := range files {
		tests, err := parseDatFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, tests...)
	}
	spec := runTreeTests(t, all, ParseOptions{}, false)
	policy := runTreeTests(t, all, ParseOptions{StripControlChars: true}, false)
	t.Logf("spec-compatible: %d/%d passed (%.2f%%)", spec.pass, spec.total, 100*float64(spec.pass)/float64(spec.total))
	t.Logf("default policy : %d/%d passed (%.2f%%)", policy.pass, policy.total, 100*float64(policy.pass)/float64(policy.total))
	out := os.Getenv("HTML5LIB_FAILURES")
	if out != "" {
		os.WriteFile(out, []byte(strings.Join(spec.failures, "\n=====\n")), 0o644)
		os.WriteFile(out+".policy", []byte(strings.Join(policy.failures, "\n=====\n")), 0o644)
	}
	if os.Getenv("HTML5LIB_STRICT") != "" {
		for _, m := range spec.failures {
			t.Error(m)
		}
	}
}

// TestRegenerateDat fills in the #document sections of a .dat file whose
// tests only have #data (and optionally #document-fragment/#script-*)
// sections. Usage: HTML5LIB_GEN=in.dat go test -run Regenerate > out.dat
// Output must be reviewed by hand before being added to testdata.
func TestRegenerateDat(t *testing.T) {
	path := os.Getenv("HTML5LIB_GEN")
	if path == "" {
		t.Skip("set HTML5LIB_GEN")
	}
	tests, err := parseDatFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for _, tt := range tests {
		sb.WriteString("#data\n" + tt.data + "\n#errors\n")
		if tt.fragment != "" {
			sb.WriteString("#document-fragment\n" + tt.fragment + "\n")
		}
		sc := false
		switch tt.scripting {
		case 1:
			sb.WriteString("#script-on\n")
			sc = true
		case -1:
			sb.WriteString("#script-off\n")
		}
		sb.WriteString("#document\n" + runTreeTest(tt, sc, ParseOptions{}) + "\n\n")
	}
	fmt.Print(sb.String())
}
