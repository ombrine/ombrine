package agent

import (
	"context"
	"fmt"
	"time"

	"browser/engine"
	"browser/mcp"
)

func (c *Controller) registerSaveTools() {
	c.add(&toolDef{
		name: "browser_save", title: "Save the page", scope: ScopeInspect, page: true, readOnly: true,
		desc: "Save the current page as it is now (typed form values, canvas pixels, shadow DOM; scripts removed). " +
			"format=mhtml (default): one MHTML archive with the page's images, style sheets, fonts and frames; " +
			"html: the original HTML source; text: the rendered text. Returns a resource link to the file (read it with resources/read) " +
			"and, if the user configured an output folder, the saved file path.",
		schema:  schema(`"format": {"type": "string", "enum": ["mhtml", "html", "text"]}`),
		handler: c.saveTool,
	})
}

func (c *Controller) saveTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Format string `json:"format"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	f, ext, mime := engine.SaveMHTML, ".mhtml", "multipart/related"
	switch a.Format {
	case "", "mhtml":
	case "html":
		f, ext, mime = engine.SaveHTMLOnly, ".html", "text/html"
	case "text":
		f, ext, mime = engine.SaveText, ".txt", "text/plain"
	default:
		return "", nil, userErr("format must be mhtml, html or text")
	}
	sctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	sp, err := t.tab.Page.SavePage(sctx, engine.SaveOptions{Format: f, MaskPasswords: f == engine.SaveHTMLOnly})
	if err != nil {
		return "", nil, userErr("saving failed: %v", err)
	}
	if blocked := c.blockedURL(sp.URL); blocked != "" {
		return "", nil, userErr("%s", blocked)
	}
	name := "page" + ext
	if h := hostOf(sp.URL); h != "" {
		name = safeFileName(h) + ext
	}
	uri := c.artifacts.put(t.s.ID, name, mime, sp.Data)
	msg := fmt.Sprintf("Saved tab %s as %s: %s", t.tab.ID, name, sizeStr(int64(len(sp.Data))))
	if f == engine.SaveMHTML {
		msg += fmt.Sprintf(", %d resources saved, %d left as links", sp.Saved, sp.Skipped)
	}
	msg += "."
	if p := c.saveOutput(name, sp.Data); p != "" {
		msg += " Saved to " + p + "."
	}
	return msg, []mcp.Content{mcp.Link(uri, name, mime, "The saved page", int64(len(sp.Data)))}, nil
}
