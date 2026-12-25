package layout

import (
	"strings"
	"testing"

	"browser/html"
	"browser/resource"
	"browser/style"
)

// TestSecGenContentCountersAndQuotesBounded verifies that counters(),
// quotes/open-quote, and repeated attr() in generated content are bounded
// against memory explosion (PARSE-01).
func TestSecGenContentCountersAndQuotesBounded(t *testing.T) {
	// 1. Deep counter-reset + counters() with a large separator.
	sep := strings.Repeat("S", 4096)
	var sb strings.Builder
	sb.WriteString(`<!doctype html><style>div { counter-reset: x; } #leaf::before { content: counters(x, "` + sep + `"); }</style><body>`)
	for i := 0; i < 200; i++ {
		sb.WriteString("<div>")
	}
	sb.WriteString(`<span id="leaf"></span>`)
	for i := 0; i < 200; i++ {
		sb.WriteString("</div>")
	}
	doc := html.ParseString(sb.String(), html.ParseOptions{})
	res := style.NewResolver(doc)
	tree := Layout(doc, res, resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	maxText := 0
	var walk func(*Box)
	walk = func(b *Box) {
		if b.kind == kindText && len(b.text) > maxText {
			maxText = len(b.text)
		}
		for _, k := range b.Kids {
			walk(k)
		}
	}
	walk(tree.Root)
	if maxText > 128<<10 {
		t.Fatalf("counters() generated %d-byte text box (expected bounded <= 128 KiB)", maxText)
	}

	// 2. Large quote string repeated via open-quote.
	q := strings.Repeat("Q", 8192)
	in2 := `<!doctype html><style>p { quotes: "` + q + `" "` + q + `"; } p::before { content: ` + strings.Repeat("open-quote ", 100) + `; }</style><body><p>hi</p>`
	doc2 := html.ParseString(in2, html.ParseOptions{})
	res2 := style.NewResolver(doc2)
	tree2 := Layout(doc2, res2, resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	maxText = 0
	walk(tree2.Root)
	if maxText > 128<<10 {
		t.Fatalf("open-quote generated %d-byte text box (expected bounded <= 128 KiB)", maxText)
	}

	// 3. Repeated attr() in content referencing a large attribute.
	bigAttr := strings.Repeat("A", 32768)
	in3 := `<!doctype html><style>p::before { content: ` + strings.Repeat("attr(data-x) ", 50) + `; }</style><body><p data-x="` + bigAttr + `">hi</p>`
	doc3 := html.ParseString(in3, html.ParseOptions{})
	res3 := style.NewResolver(doc3)
	tree3 := Layout(doc3, res3, resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	maxText = 0
	walk(tree3.Root)
	if maxText > 128<<10 {
		t.Fatalf("repeated attr() generated %d-byte text box (expected bounded <= 128 KiB)", maxText)
	}
}

// TestSecGenContentMultiByteTruncation verifies that when a multi-byte UTF-8
// rune does not fit in the remaining generated-content budget, counters()
// stops instead of skipping the wide separator and appending a later 1-byte
// counter digit.
func TestSecGenContentMultiByteTruncation(t *testing.T) {
	// Fill maxGenContentBytes - 2 bytes, then counters(x, "€") across two
	// scopes: first counter "0" takes 1 byte (leaving 1 byte < len("€")==3).
	// The 3-byte "€" must stop counters() rather than being skipped before "0".
	prefix := strings.Repeat("a", maxGenContentBytes-2)
	in := `<!doctype html><style>div { counter-reset: x; } #leaf::before { content: "` + prefix + `" counters(x, "€"); }</style><body><div><div><span id="leaf"></span></div></div>`
	doc := html.ParseString(in, html.ParseOptions{})
	res := style.NewResolver(doc)
	tree := Layout(doc, res, resource.Null{}, Viewport{W: 400, H: 300, DPR: 1})
	var got string
	var walk func(*Box)
	walk = func(b *Box) {
		if b.kind == kindText && len(b.text) > len(got) {
			got = b.text
		}
		for _, k := range b.Kids {
			walk(k)
		}
	}
	walk(tree.Root)
	want := prefix + "0"
	if got != want {
		t.Fatalf("truncated counters() produced suffix %q (len=%d), want %q (len=%d)",
			got[max(0, len(got)-8):], len(got), want[len(want)-8:], len(want))
	}
}
