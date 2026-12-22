package html

import (
	"strings"
	"testing"

	"browser/dom"
	"browser/internal/fuzzcheck"
)

var fuzzSeeds = []string{
	"<p>One<p>Two",
	"<table><tr><td>a<b>b</table>c",
	"<a><p><a>x</a></p>",
	"<svg><foreignObject><p>x</svg><math><mi><b>y",
	"<template><tr><td>x</template>",
	"<select><option>a<optgroup><option>b</select>",
	"<!DOCTYPE html PUBLIC \"-//W3C//DTD HTML 4.01//EN\"><frameset><frame>",
	"<script>a<!--<script></script>--></script>",
	"<textarea>&amp;</textarea><title>&lt;</title>",
	"&notin;&notit;&#x80;&#0;&#xD800;",
	"<?xml version=1?><!-- c --><![CDATA[x]]>",
	"<b><i><u><s>x</b>y</i>z",
	"<plaintext></plaintext>",
	"<noscript><p>x</noscript>",
	"\x00\r\n\x01\uFFFE",
}

func checkTree(t *testing.T, doc *dom.Document) {
	// Basic structural invariants: parent/sibling links are consistent.
	var check func(n *dom.Node, d int)
	check = func(n *dom.Node, d int) {
		if d > 1000 {
			t.Fatalf("tree too deep")
		}
		var prev *dom.Node
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.Parent != n || c.PrevSibling != prev {
				t.Fatalf("broken links at %s", c.NodeName())
			}
			check(c, d+1)
			if c.TemplateContent != nil {
				check(c.TemplateContent, d+1)
			}
			prev = c
		}
		if n.LastChild != prev {
			t.Fatalf("broken LastChild")
		}
	}
	check(&doc.Node, 0)
}

func FuzzParse(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s, false)
		f.Add(s, true)
	}
	for _, s := range oracleSeeds(32 << 10) {
		f.Add(s, len(s)%2 == 0)
	}
	f.Fuzz(func(t *testing.T, s string, scripting bool) {
		if len(s) > 1<<16 {
			return
		}
		fuzzcheck.Run(t, func() { fuzzParse(t, s, scripting) }, s, scripting)
	})
}

func fuzzParse(t *testing.T, s string, scripting bool) {
	recoverPanics = false
	defer func() { recoverPanics = true }()
	var writes int
	opts := ParseOptions{ScriptingEnabled: scripting}
	var p *Parser
	opts.OnScript = func(*dom.Node) {
		if writes < 3 {
			writes++
			p.DocumentWrite("<b>w</b>")
		}
	}
	p = NewParser(opts)
	// feed in two chunks to exercise suspension
	mid := len(s) / 2
	p.Write(s[:mid])
	p.Write(s[mid:])
	p.Close()
	doc := p.Document()
	checkTree(t, doc)
	out := Serialize(&doc.Node)
	// Re-parsing the serialization must not panic either.
	ParseString(out, ParseOptions{})
}

func FuzzParseFragment(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s, "div")
		f.Add(s, "table")
		f.Add(s, "svg path")
		f.Add(s, "template")
		f.Add(s, "select")
	}
	f.Fuzz(func(t *testing.T, s, ctx string) {
		if len(s) > 1<<16 {
			return
		}
		fuzzcheck.Run(t, func() { fuzzFragment(s, ctx) }, s, ctx)
	})
}

func fuzzFragment(s, ctx string) {
	recoverPanics = false
	defer func() { recoverPanics = true }()
	doc := dom.NewDocument()
	ns := dom.NamespaceHTML
	if strings.HasPrefix(ctx, "svg ") {
		ns, ctx = dom.NamespaceSVG, ctx[4:]
	}
	if !dom.IsValidElementLocalName(ctx) {
		ctx = "div"
	}
	el := doc.NewElement(ns, ctx)
	nodes := ParseFragmentString(s, el, ParseOptions{})
	for _, n := range nodes {
		_ = Serialize(n)
	}
}

// TestChunkedEqualsWhole checks that feeding input byte-by-byte produces
// the same tree as parsing it whole (tokenizer suspension correctness).
func TestChunkedEqualsWhole(t *testing.T) {
	inputs := append([]string{
		"<!DOCTYPE html><html><head><title>x</title></head><body><p class=a>Hi &amp; &notin bye</p><!-- c --><script>if(a<b)</script></body>",
		"<!doctype html public \"-//w3c//dtd html 4.0 transitional//en\"><p>x",
		"<svg><![CDATA[a]]></svg>&#x41;&#65;&amp",
		"<?pi data?><textarea>\r\nx</textarea>",
	}, fuzzSeeds...)
	for _, in := range inputs {
		want := Serialize(&ParseString(in, ParseOptions{}).Node)
		p := NewParser(ParseOptions{})
		for _, r := range in {
			p.Write(string(r))
		}
		p.Close()
		if got := Serialize(&p.Document().Node); got != want {
			t.Errorf("chunked parse differs for %q:\n got  %q\n want %q", in, got, want)
		}
		// also byte-by-byte (splitting UTF-8 sequences)
		p = NewParser(ParseOptions{})
		for i := 0; i < len(in); i++ {
			p.Write(in[i : i+1])
		}
		p.Close()
		if got := Serialize(&p.Document().Node); got != want {
			t.Errorf("bytewise parse differs for %q:\n got  %q\n want %q", in, got, want)
		}
	}
}
