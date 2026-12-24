package agent

import (
	"context"
	"fmt"
	"unicode/utf8"

	"browser/engine"
	"browser/mcp"
	"browser/reader"
)

// Reader view for agents: the page's main article (as the browser's
// reader view extracts it: title, byline, date, content without
// navigation, ads, comments or share widgets) as Markdown or plain text.
// Far fewer tokens than browser_text or browser_snapshot on articles,
// docs, blogs and forum threads.

func (c *Controller) registerReaderTools() {
	c.add(&toolDef{
		name: "browser_read_article", title: "Read the page's article", scope: ScopeInspect, page: true, readOnly: true,
		desc:   "Extract the main article of the page as the browser's reader view does (title, byline, date, reading time, then the content with headings, lists, tables, code blocks, figure captions and links; no navigation, ads, comments or share widgets). format=markdown (default) or text. Output is cut at max_chars (default 100000). Fails on pages without an article: use browser_text or browser_snapshot there.",
		schema: schema(`"format": {"type": "string", "enum": ["markdown", "text"]}, "max_chars": {"type": "integer"}`),
		handler: func(ctx context.Context, t *call) (string, []mcp.Content, error) {
			var a struct {
				Format   string `json:"format"`
				MaxChars int    `json:"max_chars"`
			}
			if err := t.parse(&a); err != nil {
				return "", nil, err
			}
			max := a.MaxChars
			if max <= 0 {
				max = defaultMaxChars
			}
			max = min(max, hardMaxChars)
			var info engine.AgentInfo
			var out string
			var aerr error
			err := do(ctx, t.tab.Page, func(d *engine.Doc) {
				info = d.AgentInfo()
				var art *reader.Article
				if art, aerr = d.ReaderArticle(); aerr != nil {
					return
				}
				if a.Format == "text" {
					out = art.Text(max*4 + 16)
				} else {
					out = art.Markdown(max*4 + 16)
				}
			})
			if err != nil {
				return "", nil, err
			}
			if aerr != nil {
				return "", nil, userErr("no article found on this page (%v); use browser_text or browser_snapshot", aerr)
			}
			note := ""
			if n := utf8.RuneCountInString(out); n > max {
				out = string([]rune(out)[:max])
				note = fmt.Sprintf(" (cut at %d of %d chars; use max_chars)", max, n)
			}
			return fmt.Sprintf("Article of tab %s%s:", t.tab.ID, note) + "\n" + wrapUntrusted(originOf(info.URL), out), nil, nil
		},
	})
}
