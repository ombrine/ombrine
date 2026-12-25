package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"math"
	"sort"
	"strings"
	"time"

	"golang.org/x/image/draw"

	"browser/dom"
	"browser/engine"
	"browser/internal/geom"
	"browser/mcp"
	"browser/textgrid"
)

const (
	defaultMaxChars = 100_000
	hardMaxChars    = 1_000_000
	maxShotSide     = 4096
	defaultShotSide = 1600
	maxShotBytes    = 5 << 20
)

func (c *Controller) registerPageTools() {
	c.add(&toolDef{
		name: "browser_snapshot", title: "Accessibility snapshot of the page", scope: ScopeInspect, page: true, readOnly: true,
		desc:   "Return the page as a compact accessibility outline (roles, names, states, values, input types) where every element has a ref like [ref=e12] for the interaction tools. Refs are per tab and stop working when the tab navigates. Cost: at most `max_chars` (default 32000 chars, about 8k tokens); a large page is cut there and the rest is summarized by its headings and landmarks with refs, so expand a part with `ref`. `viewport_only` (what is on screen, usually 1-4k tokens) is the cheapest way to read a page. Link URLs are left out unless `urls` is true.",
		schema: schema(`"ref": {"type": "string", "description": "Only this element's subtree"}, "viewport_only": {"type": "boolean", "description": "Only what is in the viewport"}, "max_chars": {"type": "integer", "description": "Size bound in characters (about 4 per token): default 32000, max 1000000"}, "urls": {"type": "boolean", "description": "Add [url=...] to links (costly on link-heavy pages)"}, "max_nodes": {"type": "integer", "description": "Default 4000, max 20000"}, "all": {"type": "boolean", "description": "Keep unnamed generic containers"}`),
		handler: func(ctx context.Context, t *call) (string, []mcp.Content, error) {
			var a struct {
				Ref          string `json:"ref"`
				ViewportOnly bool   `json:"viewport_only"`
				MaxNodes     int    `json:"max_nodes"`
				MaxChars     int    `json:"max_chars"`
				URLs         bool   `json:"urls"`
				All          bool   `json:"all"`
			}
			if err := t.parse(&a); err != nil {
				return "", nil, err
			}
			s, err := snapshotText(ctx, t.tab, engine.AgentSnapshotOptions{MaxNodes: a.MaxNodes, MaxChars: a.MaxChars,
				ViewportOnly: a.ViewportOnly, All: a.All, URLs: a.URLs}, a.Ref)
			return s, nil, err
		},
	})
	c.add(&toolDef{
		name: "browser_screenshot", title: "Screenshot", scope: ScopeInspect, page: true, readOnly: true,
		desc:    "Capture the viewport (default), the full page (`full_page`) or one element (`ref`) as an image. Large images are scaled down to `max_side` px (default 1600, max 4096); `scale` (0.1-2) scales explicitly. format png (default) or jpeg.",
		schema:  schema(`"ref": {"type": "string"}, "full_page": {"type": "boolean"}, "scale": {"type": "number"}, "max_side": {"type": "integer"}, "format": {"type": "string", "enum": ["png", "jpeg"]}, "quality": {"type": "integer", "description": "JPEG quality 1-100 (default 80)"}`),
		handler: c.screenshotTool,
	})
	c.add(&toolDef{
		name: "browser_query", title: "Query the DOM with a CSS selector", scope: ScopeInspect, page: true, readOnly: true,
		desc:    "Find elements matching a CSS selector (frames included). Returns refs usable with the interaction tools, tag, key attributes, text and box. `html` adds outerHTML (cut at 2000 chars each).",
		schema:  schema(`"selector": {"type": "string"}, "max": {"type": "integer", "description": "Default 20, max 200"}, "html": {"type": "boolean"}`, "selector"),
		handler: c.queryTool,
	})
	c.add(&toolDef{
		name: "browser_text", title: "Page text", scope: ScopeInspect, page: true, readOnly: true,
		desc:    "Extract the rendered text of the page (or of element `ref`). mode=text (default): innerText of the live page. mode=dump: the page laid out as plain text with numbered links, like `lynx -dump` (loads the current URL again in a text-mode renderer, so it shows the initial state of the page, not what was typed or clicked). Output is cut at max_chars (default 100000).",
		schema:  schema(`"ref": {"type": "string"}, "mode": {"type": "string", "enum": ["text", "dump"]}, "max_chars": {"type": "integer"}, "cols": {"type": "integer", "description": "dump width (default 100)"}`),
		handler: c.textTool,
	})
	c.add(&toolDef{
		name: "browser_style", title: "Computed style and box model", scope: ScopeInspect, page: true, readOnly: true,
		desc:    "Computed CSS values of element `ref` (a useful default set, or the listed `properties`) and its box model (content, padding, border, margin boxes in viewport CSS px).",
		schema:  schema(`"ref": {"type": "string"}, "properties": {"type": "array", "items": {"type": "string"}, "maxItems": 100}`, "ref"),
		handler: c.styleTool,
	})
}

// waitPDFText lets the PDF viewer build its text layers (at most 5 s)
// so that snapshots and text include the document's text.
func waitPDFText(ctx context.Context, tab Tab) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		pending := false
		if do(ctx, tab.Page, func(d *engine.Doc) { pending = d.AgentPDFText() }) != nil || !pending || time.Now().After(deadline) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// snapshotText renders the tab's accessibility snapshot for the agent
// (o.Root is set from ref).
func snapshotText(ctx context.Context, tab Tab, o engine.AgentSnapshotOptions, ref string) (string, error) {
	waitPDFText(ctx, tab)
	var snap engine.AgentSnapshot
	var info engine.AgentInfo
	var rerr error
	err := do(ctx, tab.Page, func(d *engine.Doc) {
		info = d.AgentInfo()
		var root *dom.Node
		if ref != "" {
			if root, rerr = d.AgentResolve(ref); rerr != nil {
				return
			}
		}
		o.Root = root
		snap = d.AgentSnapshot(o)
	})
	if err != nil {
		return "", err
	}
	if rerr != nil {
		return "", userErr("%v", rerr)
	}
	head := fmt.Sprintf("Snapshot of tab %s (%d nodes", tab.ID, snap.Nodes)
	if snap.Truncated {
		head += fmt.Sprintf(", cut: %d more not shown", snap.Omitted)
	}
	if info.Loading {
		head += ", page still loading"
	}
	head += "):"
	body := "URL: " + showURL(info.URL) + "\nTitle: " + showTitle(info.Title) + "\n" + snap.Text
	return head + "\n" + wrapUntrusted(originOf(info.URL), body), nil
}

func (c *Controller) screenshotTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref      string  `json:"ref"`
		FullPage bool    `json:"full_page"`
		Scale    float64 `json:"scale"`
		MaxSide  int     `json:"max_side"`
		Format   string  `json:"format"`
		Quality  int     `json:"quality"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	var crop image.Rectangle
	var info engine.AgentInfo
	if a.Ref != "" {
		var rerr error
		err := do(ctx, t.tab.Page, func(d *engine.Doc) {
			info = d.AgentInfo()
			n, err := d.AgentResolve(a.Ref)
			if err != nil {
				rerr = err
				return
			}
			el := d.AgentScrollIntoView(n)
			if el.Rect.Empty() {
				rerr = userErr("element %s has no box (not rendered)", a.Ref)
				return
			}
			z := info.Zoom
			if z <= 0 {
				z = 1
			}
			r := el.Rect
			crop = image.Rect(int(math.Floor(r.Min.X*z)), int(math.Floor(r.Min.Y*z)), int(math.Ceil(r.Max.X*z)), int(math.Ceil(r.Max.Y*z)))
		})
		if err != nil {
			return "", nil, err
		}
		if rerr != nil {
			return "", nil, userErr("%v", rerr)
		}
	} else if info2, err := pageInfo(ctx, t.tab); err == nil {
		info = info2
	}
	img, err := snapshotImage(ctx, t.tab.Page, a.FullPage && a.Ref == "")
	if err != nil {
		return "", nil, err
	}
	// Re-check the committed URL after rendering so a concurrent navigation
	// onto an internal or file: page cannot be captured.
	if blocked := c.committedBlocked(ctx, t.tab); blocked != "" {
		return "", nil, userErr("%s", blocked)
	}
	if a.Ref != "" {
		crop = crop.Intersect(img.Bounds())
		if crop.Empty() {
			return "", nil, userErr("element %s is outside the viewport", a.Ref)
		}
		img = img.SubImage(crop).(*image.RGBA)
	}
	b := img.Bounds()
	maxSide := a.MaxSide
	if maxSide <= 0 {
		maxSide = defaultShotSide
	}
	maxSide = min(maxSide, maxShotSide)
	scale := 1.0
	if a.Scale > 0 {
		scale = math.Max(0.05, math.Min(a.Scale, 2))
	}
	if long := float64(max(b.Dx(), b.Dy())) * scale; long > float64(maxSide) {
		scale *= float64(maxSide) / long
	}
	out := image.Image(img)
	if scale != 1 {
		out = resize(img, scale)
	}
	data, mimeType, err := encodeImage(out, a.Format, a.Quality)
	if err != nil {
		return "", nil, err
	}
	ob := out.Bounds()
	what := "viewport"
	if a.FullPage {
		what = "full page"
	}
	if a.Ref != "" {
		what = "element " + a.Ref
	}
	msg := fmt.Sprintf("Screenshot of the %s of tab %s: %dx%d px (%s, %d KB, scale %.2f of device pixels; page zoom %.2f).", what, t.tab.ID,
		ob.Dx(), ob.Dy(), mimeType, (len(data)+1023)/1024, scale, info.Zoom)
	return msg, []mcp.Content{mcp.Image(data, mimeType)}, nil
}

// snapshotImage renders the page now (bounded).
func snapshotImage(ctx context.Context, p *engine.Page, full bool) (*image.RGBA, error) {
	type res struct {
		img *image.RGBA
		err error
	}
	ch := make(chan res, 1)
	go func() {
		img, err := p.Snapshot(full)
		ch <- res{img, err}
	}()
	t := time.NewTimer(20 * time.Second)
	defer t.Stop()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, r.err
		}
		if r.img == nil {
			return nil, userErr("nothing to capture (the page has no content yet)")
		}
		return r.img, nil
	case <-t.C:
		return nil, userErr("the page did not render in time")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func resize(src *image.RGBA, scale float64) *image.RGBA {
	b := src.Bounds()
	w, h := max(1, int(float64(b.Dx())*scale+0.5)), max(1, int(float64(b.Dy())*scale+0.5))
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	if scale < 0.75 {
		// a better filter when shrinking a lot (text stays legible)
		draw.CatmullRom.Scale(dst, dst.Bounds(), src, b, draw.Src, nil)
	}
	return dst
}

// encodeImage encodes img as PNG (or JPEG), falling back to JPEG and
// then to smaller sizes so the result stays under maxShotBytes.
func encodeImage(img image.Image, format string, quality int) ([]byte, string, error) {
	if quality <= 0 || quality > 100 {
		quality = 80
	}
	for range 4 {
		var buf bytes.Buffer
		mimeType := "image/png"
		var err error
		if format == "jpeg" {
			mimeType = "image/jpeg"
			err = jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality})
		} else {
			enc := png.Encoder{CompressionLevel: png.BestSpeed}
			err = enc.Encode(&buf, img)
		}
		if err != nil {
			return nil, "", err
		}
		if buf.Len() <= maxShotBytes {
			return buf.Bytes(), mimeType, nil
		}
		if format != "jpeg" {
			format = "jpeg"
			continue
		}
		rgba, ok := img.(*image.RGBA)
		if !ok {
			rgba = image.NewRGBA(img.Bounds())
			draw.Copy(rgba, image.Point{}, img, img.Bounds(), draw.Src, nil)
		}
		img = resize(rgba, 0.7)
	}
	return nil, "", userErr("screenshot too large; use a smaller max_side or scale")
}

func (c *Controller) queryTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Selector string `json:"selector"`
		Max      int    `json:"max"`
		HTML     bool   `json:"html"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if a.Max <= 0 {
		a.Max = 20
	}
	a.Max = min(a.Max, 200)
	var lines []string
	var info engine.AgentInfo
	var qerr error
	total := 0
	err := do(ctx, t.tab.Page, func(d *engine.Doc) {
		info = d.AgentInfo()
		nodes, err := d.AgentQuery(a.Selector, a.Max+1)
		if err != nil {
			qerr = err
			return
		}
		total = len(nodes)
		for i, n := range nodes {
			if i >= a.Max {
				break
			}
			el := d.AgentElement(n)
			ref := d.AgentRef(n)
			line := fmt.Sprintf("%s <%s%s>", ref, n.LocalName, keyAttrs(n))
			if txt := oneLine(d.AgentText(n, 4096), 120); txt != "" {
				line += fmt.Sprintf(" %q", txt)
			}
			if !el.Rect.Empty() {
				line += fmt.Sprintf(" box=[%.0f,%.0f %.0fx%.0f]", el.Rect.Min.X, el.Rect.Min.Y, el.Rect.W(), el.Rect.H())
			}
			if !el.Visible {
				line += " (hidden)"
			}
			if a.HTML {
				line += "\n    " + strings.ReplaceAll(d.AgentOuterHTML(n, 2000), "\n", "\n    ") // password values masked by the engine before the cut
			}
			lines = append(lines, line)
		}
	})
	if err != nil {
		return "", nil, err
	}
	if qerr != nil {
		return "", nil, userErr("selector error: %v", qerr)
	}
	head := fmt.Sprintf("%d element(s) match %q", min(total, a.Max), oneLine(a.Selector, 200))
	if total > a.Max {
		head += fmt.Sprintf(" (more than %d; raise max)", a.Max)
	}
	if len(lines) == 0 {
		return head + ".", nil, nil
	}
	return head + ":\n" + wrapUntrusted(originOf(info.URL), strings.Join(lines, "\n")), nil, nil
}

// keyAttrs lists the attributes that identify an element, bounded.
// Password fields show their value masked.
func keyAttrs(n *dom.Node) string {
	var b strings.Builder
	pw := n.IsHTMLElement("input") && n.InputType() == "password"
	for _, at := range n.Attrs {
		switch at.Name {
		case "id", "class", "name", "type", "href", "src", "role", "aria-label", "placeholder", "value", "title", "alt", "for", "action", "method", "data-testid":
			v := oneLine(at.Value, 80)
			if pw && at.Name == "value" && v != "" {
				v = maskedValue
			}
			fmt.Fprintf(&b, " %s=%q", at.Name, v)
		}
		if b.Len() > 400 {
			b.WriteString(" …")
			break
		}
	}
	return b.String()
}

func (c *Controller) textTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref      string `json:"ref"`
		Mode     string `json:"mode"`
		MaxChars int    `json:"max_chars"`
		Cols     int    `json:"cols"`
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
	var text string
	if a.Mode == "dump" {
		if a.Ref != "" {
			return "", nil, userErr("mode=dump renders the whole page; drop ref")
		}
		var err error
		if info, err = pageInfo(ctx, t.tab); err != nil {
			return "", nil, err
		}
		if text, err = c.dumpText(ctx, t.tab, info, a.Cols); err != nil {
			return "", nil, err
		}
	} else {
		waitPDFText(ctx, t.tab)
		var rerr error
		err := do(ctx, t.tab.Page, func(d *engine.Doc) {
			info = d.AgentInfo()
			var n *dom.Node
			if a.Ref != "" {
				if n, rerr = d.AgentResolve(a.Ref); rerr != nil {
					return
				}
			}
			text = d.AgentText(n, max*4+16)
		})
		if err != nil {
			return "", nil, err
		}
		if rerr != nil {
			return "", nil, userErr("%v", rerr)
		}
	}
	runes := []rune(text)
	note := ""
	if len(runes) > max {
		text = string(runes[:max])
		note = fmt.Sprintf(" (cut at %d of %d chars; use max_chars or ref)", max, len(runes))
	}
	return fmt.Sprintf("Text of tab %s%s:", t.tab.ID, note) + "\n" + wrapUntrusted(originOf(info.URL), text), nil, nil
}

// dumpText renders u with the text-mode renderer (cmd/browser -dump) on
// a separate, short-lived page sharing the host's profile.
//
// The page is loaded again in a separate text-mode page under the tab's
// policy: JavaScript only if the tab runs it, the tab's network
// recording and offline emulation (its requests show in browser_network).
func (c *Controller) dumpText(ctx context.Context, tab Tab, info engine.AgentInfo, cols int) (string, error) {
	u := info.URL
	if info.Internal || c.blockedURL(u) != "" || u == "" || u == "about:blank" {
		return "", userErr("nothing to dump")
	}
	if tab.Rec.offline.Load() {
		return "", userErr("the tab emulates offline (browser_emulate): mode=dump loads the page again; use mode=text")
	}
	if cols <= 0 {
		cols = 100
	}
	cols = max(20, min(cols, textgrid.MaxCols))
	cfg := engine.Config{
		Width: int(float64(cols) * textgrid.CellW), Height: 50 * int(textgrid.CellH), DPR: 1,
		ScriptingEnabled: info.Scripting, Fonts: engine.TextFonts(), TextMode: true,
		OnConsole: func(string, string) {},
	}
	if prof := c.cfg.Host.Profile(); prof != nil {
		l := prof.NewLoader()
		WrapLoader(l)
		cfg.Loader, cfg.Profile = l, prof
	}
	p := engine.NewPage(cfg)
	registerPage(p, tab.Rec) // network attribution and offline emulation
	defer func() {
		unregisterPage(p)
		go p.Close()
	}()
	p.Navigate(u)
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	_ = p.WaitIdle(wctx)
	cancel()
	if wctx.Err() != nil {
		p.Abandon()
	}
	var g *textgrid.Grid
	if err := do(ctx, p, func(d *engine.Doc) { g = d.TextGrid() }); err != nil {
		return "", err
	}
	if g == nil {
		return "", userErr("text rendering failed")
	}
	return g.Dump(textgrid.DumpOptions{}), nil
}

func (c *Controller) styleTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref        string   `json:"ref"`
		Properties []string `json:"properties"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if len(a.Properties) > 100 {
		a.Properties = a.Properties[:100]
	}
	var props map[string]string
	var box engine.AgentBox
	var el engine.AgentElement
	var info engine.AgentInfo
	var rerr error
	err := do(ctx, t.tab.Page, func(d *engine.Doc) {
		info = d.AgentInfo()
		n, err := d.AgentResolve(a.Ref)
		if err != nil {
			rerr = err
			return
		}
		el = d.AgentElement(n)
		props, box = d.AgentStyle(n, a.Properties)
	})
	if err != nil {
		return "", nil, err
	}
	if rerr != nil {
		return "", nil, userErr("%v", rerr)
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "<%s> %s %q\n", el.Tag, el.Role, oneLine(el.Name, 80))
	rect := func(name string, r geom.Rect) {
		fmt.Fprintf(&b, "%s: x=%.1f y=%.1f w=%.1f h=%.1f\n", name, r.Min.X, r.Min.Y, r.W(), r.H())
	}
	rect("margin box", box.Margin)
	rect("border box", box.Border)
	rect("padding box", box.Padding)
	rect("content box", box.Content)
	b.WriteString("computed style:\n")
	for _, k := range keys {
		fmt.Fprintf(&b, "  %s: %s\n", k, oneLine(props[k], 300))
	}
	return fmt.Sprintf("Style of %s (viewport CSS px):", a.Ref) + "\n" + wrapUntrusted(originOf(info.URL), b.String()), nil, nil
}

// b64 is used by resources for blobs.
var b64 = base64.StdEncoding

const maskedValue = "••••••"
