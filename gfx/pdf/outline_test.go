package pdf

import (
	"bytes"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/pdfread"
)

func TestOutline(t *testing.T) {
	var buf bytes.Buffer
	d := New(&buf, Options{Title: "T", CreationDate: time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)})
	for range 3 {
		d.BeginPage(612, 792).End()
	}
	d.SetOutline([]OutlineItem{
		{Title: "Intro", Level: 1, Page: 0, Y: 10},
		{Title: "  Part\n a ", Level: 2, Page: 0, Y: 300},
		{Title: "Deep", Level: 4, Page: 1, Y: 0},
		{Title: "Part b", Level: 2, Page: 1, Y: 50},
		{Title: "Gone", Level: 2, Page: 7, Y: 0}, // no such page
		{Title: "", Level: 1, Page: 0},           // empty title
		{Title: "Ünïcode ✓", Level: 1, Page: 2, Y: 96},
	})
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(buf.Bytes(), []byte("/ModDate")) {
		t.Error("no ModDate")
	}
	rd, err := pdfread.Open(buf.Bytes(), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	var walk func(items []*pdfread.OutlineItem, depth int)
	walk = func(items []*pdfread.OutlineItem, depth int) {
		for _, it := range items {
			got = append(got, strings.Repeat(">", depth)+it.Title+"@"+strconv.Itoa(it.Dest.Page))
			walk(it.Children, depth+1)
		}
	}
	walk(rd.Outline(), 0)
	want := []string{"Intro@0", ">Part a@0", ">>Deep@1", ">Part b@1", "Ünïcode ✓@2"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("outline = %q, want %q", got, want)
	}
}

func TestOutlineLimits(t *testing.T) {
	var buf bytes.Buffer
	d := New(&buf, Options{})
	d.BeginPage(612, 792).End()
	items := make([]OutlineItem, 20000)
	for i := range items {
		items[i] = OutlineItem{Title: strings.Repeat("x", 3000), Level: 1 + i%40, Page: 0, Y: float64(i)}
	}
	d.SetOutline(items)
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	rd, err := pdfread.Open(buf.Bytes(), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rd.Outline()) == 0 {
		t.Fatal("no outline")
	}
	if got := cleanOutlineTitle(strings.Repeat("é", 1000)); len(got) > maxOutlineTitle+4 {
		t.Errorf("title not cut: %d bytes", len(got))
	}
}

