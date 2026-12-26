package reader

import (
	"strings"
	"testing"
)

func TestReaderSrOnlyRemovedFromHeadings(t *testing.T) {
	src := `<html><head><title>Heading test article title words</title></head><body><article>` +
		`<h2><span class="sr-only">comment</span> Reviews</h2>` +
		`<h3><span class="visually-hidden">link to section</span> Overview</h3>` +
		`<p>` + para + `</p><p>` + para + `</p></article></body></html>`
	a, err := Extract(parse(t, src), Options{})
	if err != nil {
		t.Fatal(err)
	}
	txt := a.Text(0)
	if strings.Contains(txt, "comment Reviews") {
		t.Errorf("sr-only label kept in heading:\n%s", txt)
	}
	if strings.Contains(txt, "link to section") {
		t.Errorf("visually-hidden label kept in heading:\n%s", txt)
	}
	if !strings.Contains(txt, "Reviews") || !strings.Contains(txt, "Overview") {
		t.Errorf("heading text lost:\n%s", txt)
	}
}
