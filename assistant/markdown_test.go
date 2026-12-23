package assistant

import (
	"strings"
	"testing"
)

func TestMarkdown(t *testing.T) {
	src := "# Title\n\nSome **bold** and *it* with `code` and [a link](https://example.com/x) and [bad](javascript:alert(1)).\n\n- one\n  continued\n- two\n  - nested\n1. first\n2) second\n\n> quote\n\n```go\nfmt.Println(\"<b>\")\n```\n---\n<script>alert(1)</script>"
	bs := ParseMarkdown(src)
	kinds := []MDKind{MDHeading, MDPara, MDBullet, MDBullet, MDBullet, MDNumbered, MDNumbered, MDQuote, MDCode, MDRule, MDPara}
	if len(bs) != len(kinds) {
		t.Fatalf("got %d blocks: %+v", len(bs), bs)
	}
	for i, k := range kinds {
		if bs[i].Kind != k {
			t.Errorf("block %d kind %d want %d", i, bs[i].Kind, k)
		}
	}
	var bold, code, link bool
	for _, sp := range bs[1].Spans {
		bold = bold || sp.Bold && sp.Text == "bold"
		code = code || sp.Code && sp.Text == "code"
		link = link || sp.URL == "https://example.com/x" && sp.Text == "a link"
		if strings.HasPrefix(sp.URL, "javascript") {
			t.Error("javascript: link")
		}
	}
	if !bold || !code || !link {
		t.Errorf("inline: %+v", bs[1].Spans)
	}
	if bs[4].Level != 1 || bs[6].Number != 2 || bs[8].Lang != "go" || !strings.Contains(bs[8].Code, "<b>") {
		t.Errorf("details: %+v %+v %+v", bs[4], bs[6], bs[8])
	}
	if bs[10].Spans[0].Text != "<script>alert(1)</script>" {
		t.Errorf("html must stay text: %+v", bs[10])
	}
}

func FuzzMarkdown(f *testing.F) {
	f.Add("# h\n**b** *i* `c` [l](https://x.y)\n- a\n1. b\n```\ncode\n```")
	f.Add(strings.Repeat("**", 1000) + strings.Repeat("[a](", 100))
	f.Fuzz(func(t *testing.T, s string) {
		bs := ParseMarkdown(s)
		if len(bs) > mdMaxBlocks {
			t.Fatal("too many blocks")
		}
		for _, b := range bs {
			for _, sp := range b.Spans {
				if sp.URL != "" && !strings.HasPrefix(sp.URL, "http") {
					t.Fatalf("bad url %q", sp.URL)
				}
			}
		}
	})
}
