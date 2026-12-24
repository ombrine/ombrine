package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/textgrid"
)

func TestDumpJSON(t *testing.T) {
	if testing.Short() {
		t.Skip("renders a page")
	}
	p := engine.NewPage(engine.Config{Width: int(80 * textgrid.CellW), Height: 50 * int(textgrid.CellH), DPR: 1,
		Fonts: engine.TextFonts(), TextMode: true, OnConsole: func(string, string) {}})
	defer closeBounded(p)
	p.Navigate(`data:text/html,<title>JSON dump</title><h1>Hello</h1><a href="https://example.com/a">First link</a>` +
		`<form><label>Name <input name=n value=Ada></label><select name=s><option>One<option selected>Two</select><input type=file name=f></form>`)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = p.WaitIdle(ctx)
	var g *textgrid.Grid
	var info engine.AgentInfo
	if !p.Do(ctx, func(d *engine.Doc) { g, info = d.TextGrid(), d.AgentInfo() }) || g == nil {
		t.Fatal("no grid")
	}
	b, err := marshalDumpJSON(buildDumpJSON(g, info, false))
	if err != nil {
		t.Fatal(err)
	}
	var d dumpJSON
	if err := json.Unmarshal(b, &d); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, b)
	}
	if d.Title != "JSON dump" || !strings.Contains(d.Text, "Hello") || !strings.Contains(d.Text, "First link[1]") {
		t.Errorf("title/text: %+v", d)
	}
	if strings.Contains(d.Text, "References") {
		t.Error("the text repeats the link list")
	}
	if len(d.Links) != 1 || d.Links[0].N != 1 || d.Links[0].URL != "https://example.com/a" || d.Links[0].Text != "First link" {
		t.Errorf("links: %+v", d.Links)
	}
	kinds := map[string]dumpControl{}
	for _, c := range d.Controls {
		kinds[c.Kind] = c
	}
	if c := kinds["text"]; c.Name != "n" || c.Value != "Ada" {
		t.Errorf("text control: %+v", c)
	}
	if c := kinds["select"]; len(c.Options) != 2 || len(c.Selected) != 1 || c.Selected[0] != "Two" {
		t.Errorf("select control: %+v", c)
	}
	if _, ok := kinds["file"]; !ok {
		t.Errorf("no file control: %+v", d.Controls)
	}
}
