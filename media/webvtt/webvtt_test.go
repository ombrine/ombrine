package webvtt

import (
	"strings"
	"testing"
	"time"
)

const sample = "WEBVTT - title\n\nSTYLE\n::cue { color: red }\n\nREGION\nid:fred width:40% lines:3 regionanchor:0%,100% viewportanchor:10%,90% scroll:up\n\nNOTE a comment\n\n1\n00:00:01.000 --> 00:00:02.500 align:start line:10% position:20%,line-left size:50% region:fred\n<v Bob>Hello <b>world</b></v>\nsecond line &amp; more\n\n00:01:02.003 --> 00:01:03.000 vertical:rl line:-1,end\n<c.yellow.big>Colored</c> <ruby>漢<rt>kan</rt></ruby> <00:01:02.500>later <lang en>text</lang>\n"

func TestParse(t *testing.T) {
	f, ok := Parse([]byte(sample))
	if !ok {
		t.Fatal("not parsed")
	}
	if len(f.Cues) != 2 || len(f.Regions) != 1 || len(f.Styles) != 1 {
		t.Fatalf("cues %d regions %d styles %d", len(f.Cues), len(f.Regions), len(f.Styles))
	}
	c := f.Cues[0]
	if c.ID != "1" || c.Start != time.Second || c.End != 2500*time.Millisecond || c.Align != "start" || c.Line != 10 || c.SnapToLines ||
		c.Position != 20 || c.PosAlign != "line-left" || c.Size != 50 || c.Region != "fred" {
		t.Errorf("cue 1: %+v", c)
	}
	if got := PlainText(ParseCueText(c.Text)); got != "Hello world\nsecond line & more" {
		t.Errorf("plain text %q", got)
	}
	c = f.Cues[1]
	if c.Start != time.Minute+2003*time.Millisecond || c.Vertical != "rl" || c.Line != -1 || !c.SnapToLines || c.LineAlign != "end" {
		t.Errorf("cue 2: %+v", c)
	}
	nodes := ParseCueText(c.Text)
	if len(nodes) == 0 || nodes[0].Kind != NodeClass || strings.Join(nodes[0].Classes, ".") != "yellow.big" {
		t.Errorf("cue 2 nodes: %+v", nodes)
	}
	if _, ok := Parse([]byte("WEBVTTX\n")); ok {
		t.Error("bad signature accepted")
	}
	if _, ok := Parse([]byte("\ufeffWEBVTT\n\n00:00.000 --> 00:01.000\nx")); !ok {
		t.Error("BOM + short timestamps rejected")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte(sample))
	f.Add([]byte("WEBVTT\n\n00:00.000 --> 00:01.000\n<b><i><u>x</u></i></b>"))
	f.Add([]byte("WEBVTT\n\n" + strings.Repeat("<b>", 300)))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, ok := Parse(data)
		if !ok {
			return
		}
		if len(file.Cues) > MaxCues {
			t.Fatalf("%d cues", len(file.Cues))
		}
		for _, c := range file.Cues {
			PlainText(ParseCueText(c.Text))
		}
	})
}

func FuzzCueText(f *testing.F) {
	f.Add("<v.loud Bob>hi <c.a.b>x</c><00:00:01.000>&lt;&amp;&#x41;&nbsp;")
	f.Add("<ruby>a<rt>b</ruby><lang en-US>c")
	f.Fuzz(func(t *testing.T, s string) {
		nodes := ParseCueText(s)
		_ = PlainText(nodes)
	})
}
