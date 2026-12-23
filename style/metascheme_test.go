package style

import (
	"testing"

	"browser/css"
	"browser/html"
)

func TestMetaColorScheme(t *testing.T) {
	white := css.Color{R: 255, G: 255, B: 255, A: 255}
	black := css.Color{A: 255}
	cases := []struct {
		src         string
		prefersDark bool
		scheme      string
		color       css.Color // body color (CanvasText)
	}{
		{`<meta name=color-scheme content=dark><body>x`, false, "dark", white},
		{`<meta name=color-scheme content="light dark"><body>x`, false, "light dark", black},
		{`<meta name=color-scheme content="light dark"><body>x`, true, "light dark", white},
		{`<meta name=color-scheme content="dark"><style>html{color-scheme:light}</style><body>x`, false, "light", black},
		{`<meta name=color-scheme content="dark}body{color:red"><body>x`, false, "normal", black},
		{`<body>x`, true, "normal", black},
	}
	for _, c := range cases {
		doc := html.ParseString(c.src, html.ParseOptions{})
		r := NewResolver(doc)
		r.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1, PrefersDark: c.prefersDark})
		root := r.Style(doc.DocumentElement())
		if got := root.ColorScheme.String(); got != c.scheme {
			t.Errorf("%s (dark=%v): color-scheme %q, want %q", c.src, c.prefersDark, got, c.scheme)
		}
		if got := r.Style(doc.Body()).Color; got != c.color {
			t.Errorf("%s (dark=%v): color %v, want %v", c.src, c.prefersDark, got, c.color)
		}
	}
}
