package html

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/dom"
	"browser/internal/fuzzcheck"
)

// oracleSeeds returns real-world-ish documents from the repo's testdata.
func oracleSeeds(max int) []string {
	var out []string
	files, _ := filepath.Glob("../testdata/oracle/*/*.html")
	more, _ := filepath.Glob("../layout/testdata/*.html")
	for _, p := range append(files, more...) {
		b, err := os.ReadFile(p)
		if err != nil || len(b) > max {
			continue
		}
		out = append(out, string(b))
	}
	if b, err := os.ReadFile("testdata/tree/basic.dat"); err == nil {
		for _, blk := range strings.Split(string(b), "#data\n")[1:] {
			if i := strings.Index(blk, "\n#errors"); i >= 0 {
				out = append(out, blk[:i])
			}
		}
	}
	return out
}

var writeSeeds = []struct{ src, writes string }{
	{`<script></script><p>after`, `<b>w</b>` + "\x00" + `<script></script>`},
	{`<table><script></script><tr><td>x</table>`, `<td>written` + "\x00" + `</table><p>`},
	{`<svg><script></script></svg>x`, `<circle r=1>` + "\x00" + `</svg><math>`},
	{`<select><script></script><option>a</select>`, `<option>w<script>` + "\x00" + `</script></select>`},
	{`<title><script></script></title><script>x</script>`, `<!--` + "\x00" + `-->` + "\x00" + `<plaintext>`},
	{`<p><script></script>&am<script></script>p;`, `&` + "\x00" + `#x41;`},
	{`<template><script></script></template><frameset>`, `<frame>` + "\x00" + `<noframes><script></script>`},
}

// FuzzDocumentWrite drives the parser with fuzzed Write chunk boundaries and
// (possibly nested) document.write calls from OnScript. writes holds NUL
// separated strings handed out to successive document.write calls; sched
// selects chunk sizes and per-script write counts.
func FuzzDocumentWrite(f *testing.F) {
	for _, s := range writeSeeds {
		f.Add(s.src, s.writes, []byte{1, 3, 7, 1, 200, 0, 5})
		f.Add(s.src, s.writes, []byte{0})
	}
	for i, s := range oracleSeeds(16 << 10) {
		if i%4 == 0 && strings.Contains(s, "<script") {
			f.Add(s, "<p>w</p>\x00<script>1</script>\x00<table><tr><td>", []byte{2, 17, 255, 3, 64})
		}
	}
	f.Fuzz(func(t *testing.T, src, writes string, sched []byte) {
		if len(src)+len(writes) > 1<<15 || len(sched) > 4096 {
			return
		}
		fuzzcheck.Run(t, func() { runWrites(t, src, writes, sched) }, src, writes, sched)
	})
}

func runWrites(t *testing.T, src, writes string, sched []byte) {
	recoverPanics = false
	defer func() { recoverPanics = true }()
	pieces := strings.Split(writes, "\x00")
	if len(pieces) > 64 {
		pieces = pieces[:64]
	}
	si := 0
	nextSched := func() int {
		if len(sched) == 0 {
			return 0
		}
		b := sched[si%len(sched)]
		si++
		return int(b)
	}
	budget, next := 128, 0
	var p *Parser
	opts := ParseOptions{ScriptingEnabled: nextSched()&1 == 1}
	opts.OnScript = func(*dom.Node) {
		k := nextSched() % 4
		for i := 0; i < k && budget > 0; i++ {
			budget--
			p.DocumentWrite(pieces[next%len(pieces)])
			next++
		}
	}
	p = NewParser(opts)
	for pos := 0; pos < len(src); {
		n := nextSched()
		if n == 0 {
			n = len(src) - pos
		}
		n = min(n, len(src)-pos)
		p.Write(src[pos : pos+n])
		pos += n
		if nextSched() == 0xff && budget > 0 {
			// document.write with no insertion point: must be refused, not crash
			budget--
			p.DocumentWrite(pieces[next%len(pieces)])
			next++
		}
	}
	p.Close()
	doc := p.Document()
	checkTree(t, doc)
	ParseString(Serialize(&doc.Node), ParseOptions{})
}
