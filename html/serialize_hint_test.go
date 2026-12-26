package html

import (
	"strings"
	"testing"
)

func TestSerializeSizeHintAllocs(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`<div id="root">`)
	for i := 0; i < 400; i++ {
		sb.WriteString(`<p class="item">hello <b>world</b> and <a href="/x">link</a></p>`)
	}
	sb.WriteString(`</div>`)
	doc := ParseString(sb.String(), ParseOptions{})
	root := doc.GetElementByID("root")

	// With size hints, Serialize and GetHTML allocate the output buffer once
	// rather than doubling ~12 times as strings.Builder grows from empty.
	outerAllocs := testing.AllocsPerRun(50, func() {
		_ = Serialize(root)
	})
	if outerAllocs > 3 {
		t.Errorf("Serialize(root) allocs = %.1f, want <= 3", outerAllocs)
	}
	getHTMLAllocs := testing.AllocsPerRun(50, func() {
		_ = GetHTML(root, SerializeOptions{})
	})
	if getHTMLAllocs > 3 {
		t.Errorf("GetHTML(root) allocs = %.1f, want <= 3", getHTMLAllocs)
	}
}

func BenchmarkSerializeOuter(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<div id="root">`)
	for i := 0; i < 400; i++ {
		sb.WriteString(`<p class="item">hello <b>world</b> and <a href="/x">link</a></p>`)
	}
	sb.WriteString(`</div>`)
	doc := ParseString(sb.String(), ParseOptions{})
	root := doc.GetElementByID("root")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = Serialize(root)
	}
}
