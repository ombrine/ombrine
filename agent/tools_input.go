package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"mime"
	"os"
	"path/filepath"
	"strings"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/mcp"
	"browser/platform"
)

const actionSettle = 5 * time.Second

// refProp documents the ref argument of interaction tools.
const refProp = `"ref": {"type": "string", "description": "Element ref from browser_snapshot or browser_query, e.g. e12"}`

// snapProp: interaction tools can return a fresh snapshot.
const snapProp = `"snapshot": {"type": "boolean", "description": "Also return a viewport snapshot of the page afterwards"}`

func (c *Controller) registerInputTools() {
	c.add(&toolDef{
		name: "browser_click", title: "Click an element", scope: ScopeInteract, page: true,
		desc:    "Click element `ref` like a user: it is scrolled into view, checked to be visible, enabled and not covered, then receives trusted mouse events at its center. `double` double-clicks, `button` left/right/middle, `modifiers` e.g. [\"Control\"]. Waits briefly for resulting navigation or loading, and reports navigations, new tabs and downloads it caused.",
		schema:  schema(refProp+`, "button": {"type": "string", "enum": ["left", "right", "middle"]}, "double": {"type": "boolean"}, "modifiers": {"type": "array", "items": {"type": "string", "enum": ["Alt", "Control", "Meta", "Shift"]}}, `+snapProp, "ref"),
		handler: c.clickTool,
	})
	c.add(&toolDef{
		name: "browser_hover", title: "Hover over an element", scope: ScopeInteract, page: true,
		desc:    "Move the mouse over element `ref` (scrolled into view first): :hover styles, menus and tooltips react.",
		schema:  schema(refProp+", "+snapProp, "ref"),
		handler: c.hoverTool,
	})
	c.add(&toolDef{
		name: "browser_type", title: "Type text", scope: ScopeInteract, page: true,
		desc:    "Type `text` with real key events into element `ref` (focused first) or into the focused element. `clear` empties the field first; `submit` presses Enter afterwards. For setting many fields at once prefer browser_fill_form.",
		schema:  schema(refProp+`, "text": {"type": "string"}, "clear": {"type": "boolean"}, "submit": {"type": "boolean"}, `+snapProp, "text"),
		handler: c.typeTool,
	})
	c.add(&toolDef{
		name: "browser_fill_form", title: "Fill form fields", scope: ScopeInteract, page: true,
		desc:    "Set several form fields at once. Text inputs and textareas get the value (input and change events fire as if typed), checkboxes/radios take \"true\"/\"false\", selects take an option value or label, contenteditable elements ([editable]) take plain text. Typed inputs use the HTML value formats: date YYYY-MM-DD, time HH:MM, datetime-local YYYY-MM-DDTHH:MM, month YYYY-MM, week YYYY-Www, color #rrggbb. File inputs ([type=file]) need browser_upload_file.",
		schema:  schema(`"fields": {"type": "array", "maxItems": 100, "items": {"type": "object", "properties": {"ref": {"type": "string"}, "value": {"type": "string"}}, "required": ["ref", "value"]}}, `+snapProp, "fields"),
		handler: c.fillTool,
	})
	c.add(&toolDef{
		name: "browser_select_option", title: "Select options", scope: ScopeInteract, page: true,
		desc:    "Select option(s) of the <select> element `ref` by value or visible label (several only for multiple selects).",
		schema:  schema(refProp+`, "values": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 100}, `+snapProp, "ref", "values"),
		handler: c.selectTool,
	})
	c.add(&toolDef{
		name: "browser_press_key", title: "Press a key", scope: ScopeInteract, page: true,
		desc:    "Press a key or combination, e.g. \"Enter\", \"Escape\", \"ArrowDown\", \"Tab\", \"Shift+Tab\", \"Control+a\", \"a\". With `ref` the element is focused first.",
		schema:  schema(`"key": {"type": "string"}, `+refProp+`, `+snapProp, "key"),
		handler: c.pressTool,
	})
	c.add(&toolDef{
		name: "browser_drag", title: "Drag and drop", scope: ScopeInteract, page: true,
		desc:    "Drag from element `from_ref` to element `to_ref` with the left mouse button (HTML drag and drop and mouse-driven widgets).",
		schema:  schema(`"from_ref": {"type": "string"}, "to_ref": {"type": "string"}, `+snapProp, "from_ref", "to_ref"),
		handler: c.dragTool,
	})
	c.add(&toolDef{
		name: "browser_scroll", title: "Scroll", scope: ScopeInteract, page: true,
		desc:    "Scroll the page or the scroll container under element `ref`: by `dx`/`dy` CSS px (mouse wheel, positive = right/down), or `to`: top/bottom. With only `ref`, scrolls the element into view.",
		schema:  schema(refProp + `, "dx": {"type": "number"}, "dy": {"type": "number"}, "to": {"type": "string", "enum": ["top", "bottom"]}, ` + snapProp),
		handler: c.scrollTool,
	})
	c.add(&toolDef{
		name: "browser_upload_file", title: "Upload files", scope: ScopeUpload, page: true,
		desc:    "Set the files of the <input type=file> element `ref`. `paths` are relative to the upload folder the user configured (nothing outside it can be read). Total size at most 50 MB. The files are submitted with the form (multipart/form-data) and visible to page script; the snapshot shows them as [files=...].",
		schema:  schema(refProp+`, "paths": {"type": "array", "items": {"type": "string"}, "minItems": 1, "maxItems": 20}`, "ref", "paths"),
		handler: c.uploadTool,
	})
	c.add(&toolDef{
		name: "browser_handle_dialog", title: "Answer a JavaScript dialog", scope: ScopeInteract, page: true, dialogOK: true,
		desc:    "Answer the open alert/confirm/prompt/beforeunload dialog: accept (OK) or dismiss (Cancel); `prompt_text` is the answer to a prompt.",
		schema:  schema(`"accept": {"type": "boolean"}, "prompt_text": {"type": "string"}`, "accept"),
		handler: c.dialogTool,
	})
}

// target is a resolved element ready for pointer input.
type target struct {
	x, y float64 // device px in the page viewport
	el   engine.AgentElement
	info engine.AgentInfo
}

// pointAt scrolls ref into view and returns its center, checking that
// it is visible and that the hit target there is the element itself (or
// inside it). Covered elements are retried for a second.
func pointAt(ctx context.Context, tab Tab, ref string, needEnabled bool) (target, error) {
	deadline := time.Now().Add(time.Second)
	for {
		var tg target
		var perr error
		var covered string
		err := do(ctx, tab.Page, func(d *engine.Doc) {
			tg.info = d.AgentInfo()
			n, err := d.AgentResolve(ref)
			if err != nil {
				perr = userErr("%v", err)
				return
			}
			el := d.AgentScrollIntoView(n)
			tg.el = el
			if el.Rect.Empty() || !el.Visible {
				perr = userErr("element %s (%s) is not visible", ref, el.Role) // names are page text: not outside untrusted blocks
				return
			}
			if needEnabled && !el.Enabled {
				perr = userErr("element %s (%s) is disabled", ref, el.Role)
				return
			}
			vw, vh := tg.info.ViewW, tg.info.ViewH
			r := el.Rect
			x0, y0 := math.Max(r.Min.X, 0), math.Max(r.Min.Y, 0)
			x1, y1 := math.Min(r.Max.X, vw), math.Min(r.Max.Y, vh)
			if x1 <= x0 || y1 <= y0 {
				perr = userErr("element %s is outside the viewport and could not be scrolled into view", ref)
				return
			}
			cx, cy := (x0+x1)/2, (y0+y1)/2
			if hit := d.AgentHitTest(cx, cy); hit != nil && !related(hit, n) {
				covered = fmt.Sprintf("<%s%s> (%s)", hit.LocalName, keyAttrs(hit), d.AgentRef(hit))
			}
			z := tg.info.Zoom
			if z <= 0 {
				z = 1
			}
			tg.x, tg.y = cx*z, cy*z
		})
		if err != nil {
			return tg, err
		}
		if perr != nil {
			return tg, perr
		}
		if covered == "" {
			return tg, nil
		}
		if time.Now().After(deadline) {
			return tg, userErr("element %s is covered by another element %s at its center; close or scroll away the overlay first", ref, wrapUntrusted("", oneLine(covered, 300)))
		}
		select {
		case <-ctx.Done():
			return tg, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// related: hit is n, inside n, a label/ancestor relation that still
// delivers the click to n (n inside hit happens for pointer-events:none
// children and for inline wrappers).
func related(hit, n *dom.Node) bool {
	return ancestorOf(n, hit) || ancestorOf(hit, n) || labelFor(hit, n)
}

func ancestorOf(a, b *dom.Node) bool {
	for i, x := 0, b; x != nil && i < 4096; i, x = i+1, x.Parent {
		if x == a {
			return true
		}
	}
	return false
}

func labelFor(hit, n *dom.Node) bool {
	for i, x := 0, hit; x != nil && i < 64; i, x = i+1, x.Parent {
		if x.Type == dom.ElementNode && x.LocalName == "label" {
			if id := n.ID(); id != "" {
				if f, ok := x.GetAttribute("for"); ok && f == id {
					return true
				}
			}
			return ancestorOf(x, n)
		}
	}
	return false
}

func mods(names []string) platform.Mods {
	var m platform.Mods
	for _, s := range names {
		switch strings.ToLower(s) {
		case "alt":
			m |= platform.ModAlt
		case "control", "ctrl":
			m |= platform.ModCtrl
		case "meta", "command", "cmd":
			m |= platform.ModMeta
		case "shift":
			m |= platform.ModShift
		}
	}
	return m
}

func (c *Controller) clickTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref       string   `json:"ref"`
		Button    string   `json:"button"`
		Double    bool     `json:"double"`
		Modifiers []string `json:"modifiers"`
		Snapshot  bool     `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	tg, err := pointAt(ctx, t.tab, a.Ref, true)
	if err != nil {
		return "", nil, err
	}
	btn, mask := platform.ButtonLeft, platform.ButtonsLeft
	switch a.Button {
	case "right":
		btn, mask = platform.ButtonRight, platform.ButtonsRight
	case "middle":
		btn, mask = platform.ButtonMiddle, platform.ButtonsMiddle
	}
	m := mods(a.Modifiers)
	before := t.actionStart()
	x, y := int(math.Round(tg.x)), int(math.Round(tg.y))
	p := t.tab.Page
	p.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove, Mods: m})
	clicks := 1
	if a.Double {
		clicks = 2
	}
	for range clicks {
		p.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: btn, Buttons: mask, Mods: m})
		p.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: btn, Mods: m})
	}
	verb := "Clicked"
	if a.Double {
		verb = "Double-clicked"
	}
	return c.afterAction(ctx, t, before, fmt.Sprintf("%s %s (%s).", verb, a.Ref, tg.el.Role), a.Snapshot)
}

func (c *Controller) hoverTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref      string `json:"ref"`
		Snapshot bool   `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	tg, err := pointAt(ctx, t.tab, a.Ref, false)
	if err != nil {
		return "", nil, err
	}
	before := t.actionStart()
	t.tab.Page.SendInput(platform.MouseEvent{X: int(math.Round(tg.x)), Y: int(math.Round(tg.y)), Kind: platform.MouseMove})
	return c.afterAction(ctx, t, before, fmt.Sprintf("Hovering over %s (%s).", a.Ref, tg.el.Role), a.Snapshot)
}

// focusRef focuses ref (no pointer events). It reports the element.
func focusRef(ctx context.Context, tab Tab, ref string, clear bool) (engine.AgentElement, error) {
	var el engine.AgentElement
	var ferr error
	err := do(ctx, tab.Page, func(d *engine.Doc) {
		n, err := d.AgentResolve(ref)
		if err != nil {
			ferr = userErr("%v", err)
			return
		}
		el = d.AgentScrollIntoView(n)
		if !el.Enabled {
			ferr = userErr("element %s is disabled", ref)
			return
		}
		if clear {
			if err := d.AgentSetValue(n, ""); err != nil {
				ferr = userErr("cannot clear %s: %v", ref, err)
				return
			}
		}
		if !d.AgentFocus(n) {
			ferr = userErr("element %s (%s) cannot take keyboard focus", ref, el.Role)
		}
	})
	if err != nil {
		return el, err
	}
	return el, ferr
}

const maxTypeRunes = 100_000

func (c *Controller) typeTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref      string `json:"ref"`
		Text     string `json:"text"`
		Clear    bool   `json:"clear"`
		Submit   bool   `json:"submit"`
		Snapshot bool   `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if len([]rune(a.Text)) > maxTypeRunes {
		return "", nil, userErr("text too long (max %d characters)", maxTypeRunes)
	}
	where := "the focused element"
	if a.Ref != "" {
		el, err := focusRef(ctx, t.tab, a.Ref, a.Clear)
		if err != nil {
			return "", nil, err
		}
		where = fmt.Sprintf("%s (%s)", a.Ref, el.Role)
		if !a.Clear && el.Editable {
			// type after the existing text, not over a focus selection
			pressCombo(t.tab.Page, docEndKey())
		}
	}
	before := t.actionStart()
	typeText(t.tab.Page, a.Text)
	if a.Submit {
		pressCombo(t.tab.Page, keySpec{key: "Enter", code: "Enter", text: "\r"})
	}
	msg := fmt.Sprintf("Typed %d characters into %s", len([]rune(a.Text)), where)
	if a.Submit {
		msg += " and pressed Enter"
	}
	return c.afterAction(ctx, t, before, msg+".", a.Snapshot)
}

func (c *Controller) fillTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Fields []struct {
			Ref   string `json:"ref"`
			Value string `json:"value"`
		} `json:"fields"`
		Snapshot bool `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if len(a.Fields) == 0 || len(a.Fields) > 100 {
		return "", nil, userErr("fields must have 1 to 100 entries")
	}
	before := t.actionStart()
	var results []string
	var ferr error
	err := do(ctx, t.tab.Page, func(d *engine.Doc) {
		for _, f := range a.Fields {
			n, err := d.AgentResolve(f.Ref)
			if err != nil {
				ferr = userErr("%s: %v", f.Ref, err)
				return
			}
			el := d.AgentScrollIntoView(n)
			switch {
			case n.LocalName == "select":
				sel, err := d.AgentSelectOptions(n, []string{f.Value})
				if err != nil {
					ferr = userErr("%s: %v", f.Ref, err)
					return
				}
				results = append(results, f.Ref+" selected "+wrapUntrusted("", oneLine(strings.Join(sel, ", "), 300)))
			case el.InputType == "checkbox" || el.InputType == "radio" || el.Role == "checkbox" || el.Role == "radio" || el.Role == "switch":
				on := truthy(f.Value)
				if err := d.AgentSetChecked(n, on); err != nil {
					ferr = userErr("%s: %v", f.Ref, err)
					return
				}
				results = append(results, fmt.Sprintf("%s checked=%v", f.Ref, on))
			default:
				if err := d.AgentSetValue(n, f.Value); err != nil {
					ferr = userErr("%s: %v", f.Ref, err)
					return
				}
				results = append(results, fmt.Sprintf("%s filled (%d chars)", f.Ref, len([]rune(f.Value))))
			}
		}
	})
	if err != nil {
		return "", nil, err
	}
	if ferr != nil {
		if len(results) > 0 {
			ferr = userErr("%v (done before the error: %s)", ferr, strings.Join(results, "; "))
		}
		return "", nil, ferr
	}
	return c.afterAction(ctx, t, before, "Filled: "+strings.Join(results, "; ")+".", a.Snapshot)
}

func truthy(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "true", "1", "yes", "on", "checked", "y":
		return true
	}
	return false
}

func (c *Controller) selectTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref      string   `json:"ref"`
		Values   []string `json:"values"`
		Snapshot bool     `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	before := t.actionStart()
	var sel []string
	var serr error
	err := do(ctx, t.tab.Page, func(d *engine.Doc) {
		n, err := d.AgentResolve(a.Ref)
		if err != nil {
			serr = userErr("%v", err)
			return
		}
		d.AgentScrollIntoView(n)
		sel, serr = d.AgentSelectOptions(n, a.Values)
	})
	if err != nil {
		return "", nil, err
	}
	if serr != nil {
		return "", nil, userErr("%v", serr)
	}
	return c.afterAction(ctx, t, before, fmt.Sprintf("Selected in %s: %s.", a.Ref, wrapUntrusted("", strings.Join(sel, ", "))), a.Snapshot)
}

func (c *Controller) pressTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Key      string `json:"key"`
		Ref      string `json:"ref"`
		Snapshot bool   `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	ks, err := parseKeyCombo(a.Key)
	if err != nil {
		return "", nil, err
	}
	if a.Ref != "" {
		if _, err := focusRef(ctx, t.tab, a.Ref, false); err != nil {
			return "", nil, err
		}
	}
	before := t.actionStart()
	pressCombo(t.tab.Page, ks)
	return c.afterAction(ctx, t, before, fmt.Sprintf("Pressed %s.", oneLine(a.Key, 40)), a.Snapshot)
}

func (c *Controller) dragTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		From     string `json:"from_ref"`
		To       string `json:"to_ref"`
		Snapshot bool   `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	from, err := pointAt(ctx, t.tab, a.From, true)
	if err != nil {
		return "", nil, err
	}
	p := t.tab.Page
	before := t.actionStart()
	fx, fy := int(math.Round(from.x)), int(math.Round(from.y))
	p.SendInput(platform.MouseEvent{X: fx, Y: fy, Kind: platform.MouseMove})
	p.SendInput(platform.MouseEvent{X: fx, Y: fy, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	// the target may only become reachable once the drag started (its
	// position is read after the press)
	time.Sleep(50 * time.Millisecond)
	to, err := pointAt(ctx, t.tab, a.To, false)
	if err != nil {
		p.SendInput(platform.MouseEvent{X: fx, Y: fy, Kind: platform.MouseUp, Button: platform.ButtonLeft})
		return "", nil, err
	}
	const steps = 8
	for i := 1; i <= steps; i++ {
		x := from.x + (to.x-from.x)*float64(i)/steps
		y := from.y + (to.y-from.y)*float64(i)/steps
		p.SendInput(platform.MouseEvent{X: int(math.Round(x)), Y: int(math.Round(y)), Kind: platform.MouseMove, Buttons: platform.ButtonsLeft})
		time.Sleep(16 * time.Millisecond)
	}
	p.SendInput(platform.MouseEvent{X: int(math.Round(to.x)), Y: int(math.Round(to.y)), Kind: platform.MouseUp, Button: platform.ButtonLeft})
	return c.afterAction(ctx, t, before, fmt.Sprintf("Dragged %s to %s.", a.From, a.To), a.Snapshot)
}

func (c *Controller) scrollTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref      string  `json:"ref"`
		DX       float64 `json:"dx"`
		DY       float64 `json:"dy"`
		To       string  `json:"to"`
		Snapshot bool    `json:"snapshot"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	before := t.actionStart()
	var info engine.AgentInfo
	x, y := -1.0, -1.0
	var serr error
	err := do(ctx, t.tab.Page, func(d *engine.Doc) {
		info = d.AgentInfo()
		if a.Ref != "" {
			n, err := d.AgentResolve(a.Ref)
			if err != nil {
				serr = userErr("%v", err)
				return
			}
			el := d.AgentScrollIntoView(n)
			if !el.Rect.Empty() {
				x, y = (el.Rect.Min.X+el.Rect.Max.X)/2, (el.Rect.Min.Y+el.Rect.Max.Y)/2
			}
		}
	})
	if err != nil {
		return "", nil, err
	}
	if serr != nil {
		return "", nil, serr
	}
	dx, dy := clampF(a.DX, 1e6), clampF(a.DY, 1e6)
	switch a.To {
	case "top":
		dx, dy = 0, -1e7
	case "bottom":
		dx, dy = 0, 1e7
	}
	if dx != 0 || dy != 0 {
		z := info.Zoom
		if z <= 0 {
			z = 1
		}
		if x < 0 {
			x, y = info.ViewW/2, info.ViewH/2
		}
		t.tab.Page.SendInput(platform.WheelEvent{X: int(x * z), Y: int(y * z), DX: dx, DY: dy, DeltaMode: platform.DeltaPixel})
	}
	settle(ctx, t.tab, time.Second)
	after, _ := pageInfo(ctx, t.tab)
	msg := fmt.Sprintf("Scrolled; viewport now at x=%.0f y=%.0f of a %.0fx%.0f page (viewport %.0fx%.0f).", after.ScrollX, after.ScrollY, after.DocW, after.DocH, after.ViewW, after.ViewH)
	if dx == 0 && dy == 0 && a.Ref != "" {
		msg = fmt.Sprintf("Scrolled %s into view; viewport at x=%.0f y=%.0f.", a.Ref, after.ScrollX, after.ScrollY)
	}
	return c.afterAction(ctx, t, before, msg, a.Snapshot)
}

func clampF(v, m float64) float64 {
	if math.IsNaN(v) {
		return 0
	}
	return math.Max(-m, math.Min(m, v))
}

const maxUploadBytes = 50 << 20

func (c *Controller) uploadTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Ref   string   `json:"ref"`
		Paths []string `json:"paths"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if len(a.Paths) == 0 || len(a.Paths) > 20 {
		return "", nil, userErr("paths must have 1 to 20 entries")
	}
	files, err := c.readUploads(a.Paths)
	if err != nil {
		return "", nil, err
	}
	before := t.actionStart()
	var uerr error
	err = do(ctx, t.tab.Page, func(d *engine.Doc) {
		n, err := d.AgentResolve(a.Ref)
		if err != nil {
			uerr = userErr("%v", err)
			return
		}
		if n.LocalName != "input" || !strings.EqualFold(n.GetAttr("type"), "file") {
			uerr = userErr("element %s is not an <input type=file>", a.Ref)
			return
		}
		uerr = d.AgentSetFiles(n, files)
	})
	if err != nil {
		return "", nil, err
	}
	if uerr != nil {
		return "", nil, uerr
	}
	var names []string
	for _, f := range files {
		names = append(names, fmt.Sprintf("%s (%d bytes)", f.Name, len(f.Data)))
	}
	return c.afterAction(ctx, t, before, "Set files of "+a.Ref+": "+strings.Join(names, ", ")+".", false)
}

// readUploads reads files confined to the upload directory: relative
// paths only, resolved with symlinks, regular files, bounded size.
func (c *Controller) readUploads(paths []string) ([]engine.AgentFile, error) {
	// os.Root: every open resolves inside the folder (".." and symbolic
	// links leaving it fail), with no check-then-open window
	root, err := os.OpenRoot(c.cfg.UploadDir)
	if err != nil {
		return nil, userErr("the upload folder is not accessible")
	}
	defer root.Close()
	var out []engine.AgentFile
	left := int64(maxUploadBytes)
	for _, rel := range paths {
		if rel == "" || filepath.IsAbs(rel) || strings.ContainsRune(rel, 0) || filepath.VolumeName(rel) != "" {
			return nil, userErr("%q: paths must be relative to the upload folder", oneLine(rel, 100))
		}
		for _, part := range strings.FieldsFunc(rel, func(r rune) bool { return r == '/' || r == filepath.Separator }) {
			if part == ".." {
				return nil, userErr("%q is outside the upload folder (\"..\" is not allowed)", oneLine(rel, 100))
			}
		}
		f, err := root.OpenFile(filepath.Clean(rel), os.O_RDONLY|uploadNonblock, 0)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil, userErr("%q: no such file in the upload folder", oneLine(rel, 100))
			}
			return nil, userErr("%q is outside the upload folder or not readable", oneLine(rel, 100))
		}
		data, rerr := readUpload(f, left)
		f.Close()
		if rerr != nil {
			return nil, userErr("%q: %v", oneLine(rel, 100), rerr)
		}
		left -= int64(len(data))
		typ := mime.TypeByExtension(filepath.Ext(rel))
		if typ == "" {
			typ = "application/octet-stream"
		}
		out = append(out, engine.AgentFile{Name: filepath.Base(rel), Type: typ, Data: data})
	}
	return out, nil
}

// readUpload reads regular file f, at most limit bytes (the budget left
// of maxUploadBytes).
func readUpload(f *os.File, limit int64) ([]byte, error) {
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if st.Size() > limit {
		return nil, fmt.Errorf("files too large (max %d MB in total)", maxUploadBytes>>20)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("files too large (max %d MB in total)", maxUploadBytes>>20)
	}
	return data, nil
}

func (c *Controller) dialogTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Accept     bool   `json:"accept"`
		PromptText string `json:"prompt_text"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	before := t.actionStart()
	d, ok := t.tab.Rec.AnswerDialog(a.Accept, a.PromptText)
	if !ok {
		return "", nil, userErr("no dialog is open")
	}
	verb := "Dismissed"
	if a.Accept {
		verb = "Accepted"
	}
	return c.afterAction(ctx, t, before, fmt.Sprintf("%s the %s dialog.", verb, d.Kind), false)
}

// before records the state an action starts from.
type before struct {
	url   string
	seq   int64
	start time.Time
	tabs  map[string]bool // every tab of the host
}

func (t *call) actionStart() before {
	tab := t.tab
	tab.Rec.mu.Lock()
	u := tab.Rec.lastURL
	tab.Rec.mu.Unlock()
	b := before{url: u, seq: tab.Rec.LastSeq(), start: time.Now(), tabs: map[string]bool{}}
	for _, x := range t.c.cfg.Host.Tabs() {
		b.tabs[x.ID] = true
	}
	return b
}

// sideEffects reports what an action caused besides changing the page:
// tabs it opened and downloads.
func (c *Controller) sideEffects(t *call, b before) string {
	var out []string
	if b.tabs != nil {
		visible := map[string]bool{}
		for _, x := range c.visibleTabs(t) {
			visible[x.ID] = true
		}
		for _, x := range c.cfg.Host.Tabs() {
			if b.tabs[x.ID] {
				continue
			}
			if visible[x.ID] {
				out = append(out, "A new tab opened: "+x.ID+" "+wrapUntrusted(originOf(x.URL), oneLine(x.URL, 300))+
					" (it is not the current tab: browser_tabs {\"action\":\"select\",\"id\":\""+x.ID+"\"} switches to it).")
			} else {
				out = append(out, "A new tab opened; this session cannot use it (it needs the all_tabs permission).")
			}
		}
	}
	for _, e := range t.tab.Rec.Console(b.seq, "error", 0) {
		if strings.HasPrefix(e.Text, "Download") && strings.Contains(e.Text, "refused") {
			why := "downloads are refused by this browser"
			if strings.Contains(e.Text, "downloads are disabled") {
				why = "downloads are disabled in this browser (the -mcp browser saves no files)"
			}
			out = append(out, "A download was refused: "+why+"; nothing was saved.")
			break
		}
	}
	if !b.start.IsZero() {
		for _, e := range t.tab.Rec.Network() {
			if e.Dest != "document" || e.Start.Before(b.start) || e.RespHeaders == nil {
				continue
			}
			if cd := strings.ToLower(e.RespHeaders.Get("Content-Disposition")); strings.HasPrefix(strings.TrimSpace(cd), "attachment") && c.cfg.Host.Downloads() != nil {
				out = append(out, "A download started: "+wrapUntrusted(originOf(e.URL), oneLine(e.URL, 300))+" (browser_downloads lists downloads).")
			}
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "\n" + strings.Join(out, "\n")
}

// afterAction waits for the page to settle and reports what changed:
// navigation, new console errors, optionally a snapshot.
func (c *Controller) afterAction(ctx context.Context, t *call, b before, msg string, snap bool) (string, []mcp.Content, error) {
	settle(ctx, t.tab, actionSettle)
	out := msg
	if t.tab.Rec.Dialog() != nil {
		return out, nil, nil // the trailer describes it
	}
	info, err := pageInfo(ctx, t.tab)
	if err == nil {
		if blocked := c.blockedURL(info.URL); blocked != "" || info.Internal {
			out += " The tab navigated to a page agents cannot read."
			return out, nil, nil
		}
	}
	if err == nil && info.URL != b.url && b.url != "" {
		out += "\nThe page navigated:\n" + wrapUntrusted(originOf(info.URL), "URL: "+showURL(info.URL)+"\nTitle: "+showTitle(info.Title))
	}
	if err == nil && info.PendingURL != "" {
		if blocked := c.blockedURL(info.PendingURL); blocked != "" {
			out += " The tab is navigating to a page agents cannot read."
			return out, nil, nil
		}
		out += "\nA navigation is in progress (loading: true) to:\n" + wrapUntrusted(originOf(info.PendingURL), "URL: "+showURL(info.PendingURL)) +
			"\nbrowser_wait_for can wait for it."
	} else if err == nil && info.Loading {
		out += "\nThe page is still loading (browser_wait_for can wait)."
	}
	out += c.sideEffects(t, b)
	out += consoleSummary(t.tab.Rec, b.seq)
	if snap {
		s, err := snapshotText(ctx, t.tab, engine.AgentSnapshotOptions{ViewportOnly: true}, "")
		if err == nil {
			out += "\n" + s
		}
	}
	return out, nil, nil
}
