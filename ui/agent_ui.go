package ui

import (
	"context"
	"image"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/a11y"
	"browser/agent"
	"browser/gfx"
	"browser/internal/geom"
	"browser/platform"
)

// Agent control chrome: the approval and elevation prompts, the
// "controlled by an AI agent" bar below the toolbar, the compact
// indicator in fullscreen and the tab strip marker of agent-owned tabs.
//
// Everything here is browser chrome drawn outside (or, for the prompt
// and the fullscreen indicator, over) the page area from trusted state
// only: pages cannot draw into it, cover it, trigger it or answer it.
// Prompts take input only from platform events (a page's synthetic
// events never reach the chrome), ignore input for agentPromptGuard
// after they appear (no click-through, no accidental Enter), focus Deny
// by default and deny after agentPromptTimeout. Client names are
// self-reported by the agent: they are labelled as unverified and
// stripped of control and bidi formatting characters (cleanAgentText).

// Agent chrome colours (colAgent...) are in theme.go: a saturated violet
// no theme uses, the same in light, dark and private windows.

const (
	agentBarH    = 28.0
	agentBtnPad  = 12.0
	agentPillH   = 26.0
	agentPromptW = 500.0
	agentRowH    = 20.0
	agentCheckH  = 24.0
)

// ---------------------------------------------------------------------------
// Prompts

type agentPromptKind int

const (
	promptApprove agentPromptKind = iota
	promptElevate
)

// agentScopeOpt is a checkbox of the approval prompt.
type agentScopeOpt struct {
	label  string
	scopes []agent.Scope
	on     bool
}

type agentAnswer struct {
	allow  bool
	scopes agent.Scopes
}

// agentPrompt is a pending question to the user. win, deadline and the
// texts are set before the prompt is published; the interaction fields
// are only touched on win's UI goroutine.
type agentPrompt struct {
	kind      agentPromptKind
	transport string
	client    string // self-reported, cleaned
	version   string
	remote    string
	scope     agent.Scope
	why       string
	opts      []agentScopeOpt
	reply     chan agentAnswer // buffered (1)
	deadline  time.Time
	win       *Browser

	shownAt time.Time // first painted (input guard)
	focus   int       // control index: options..., deny, allow
	hover   int       // -1 none
	press   int
}

func newApprovePrompt(client, version, remote, uploadDir string) *agentPrompt {
	p := &agentPrompt{kind: promptApprove, transport: "http", client: client, version: version, remote: remote,
		reply: make(chan agentAnswer, 1), hover: -1, press: -1}
	p.opts = []agentScopeOpt{
		{label: "Evaluate JavaScript in pages", scopes: []agent.Scope{agent.ScopeEval}},
		{label: "Read and change cookies and site storage", scopes: []agent.Scope{agent.ScopeStorage, agent.ScopeStorageWrite}},
	}
	if uploadDir != "" {
		p.opts = append(p.opts, agentScopeOpt{label: "Upload files from " + cleanAgentText(uploadDir, 60), scopes: []agent.Scope{agent.ScopeUpload}})
	}
	p.opts = append(p.opts,
		agentScopeOpt{label: "Search history, bookmarks and downloads", scopes: []agent.Scope{agent.ScopeBrowserData}},
		agentScopeOpt{label: "Access all open tabs, not only tabs the agent opens", scopes: []agent.Scope{agent.ScopeAllTabs}},
	)
	p.focus = len(p.opts) // Deny
	return p
}

func newElevatePrompt(client string, scope agent.Scope, why, uploadDir string) *agentPrompt {
	p := &agentPrompt{kind: promptElevate, client: client, scope: scope, why: why,
		reply: make(chan agentAnswer, 1), hover: -1, press: -1}
	return p
}

// scopeText is the elevation prompt's description of p.scope.
func (p *agentPrompt) scopeText() string {
	switch p.scope {
	case agent.ScopeEval:
		return "evaluate JavaScript in pages"
	case agent.ScopeStorage:
		return "read cookies and site storage"
	case agent.ScopeStorageWrite:
		return "change cookies and site storage"
	case agent.ScopeUpload:
		return "upload files from your upload folder"
	case agent.ScopeBrowserData:
		return "search your history, bookmarks and downloads"
	case agent.ScopeAllTabs:
		return "access all open tabs, not only tabs it opened"
	case agent.ScopeInteract:
		return "navigate, click and type in pages"
	case agent.ScopeInspect:
		return "read pages"
	}
	return cleanAgentText(agent.ScopeDescription(p.scope), 80)
}

func (p *agentPrompt) controls() int { return len(p.opts) + 2 }
func (p *agentPrompt) denyIdx() int  { return len(p.opts) }
func (p *agentPrompt) allowIdx() int { return len(p.opts) + 1 }

// ask shows p (after the prompts before it) and waits for the answer,
// ctx's end or the timeout (deny).
func (aa *agentApp) ask(ctx context.Context, p *agentPrompt) agentAnswer {
	aa.mu.Lock()
	if aa.done || len(aa.prompts) >= agentMaxPrompts {
		aa.mu.Unlock()
		return agentAnswer{}
	}
	p.deadline = time.Now().Add(agentPromptTimeout)
	aa.prompts = append(aa.prompts, p)
	aa.mu.Unlock()
	aa.showHead()
	t := time.NewTimer(agentPromptTimeout)
	defer t.Stop()
	tick := time.NewTicker(time.Second) // countdown repaint
	defer tick.Stop()
	for {
		select {
		case a := <-p.reply:
			aa.removePrompt(p)
			return a
		case <-ctx.Done():
			aa.removePrompt(p)
			return agentAnswer{}
		case <-t.C:
			aa.removePrompt(p)
			return agentAnswer{}
		case <-tick.C:
			if w := aa.promptWin(p); w != nil {
				w.post(func() { w.dirtyCh = true })
			}
		}
	}
}

func (aa *agentApp) promptWin(p *agentPrompt) *Browser {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	return p.win
}

// showHead gives the first prompt a window (the one the user used last)
// and makes it show the prompt.
func (aa *agentApp) showHead() {
	aa.mu.Lock()
	if len(aa.prompts) == 0 {
		aa.mu.Unlock()
		return
	}
	p := aa.prompts[0]
	if p.win == nil {
		w := aa.lastWin
		if w == nil || aa.closing[w] || w.privateWindow() {
			w = nil
			for _, x := range aa.a.windows() {
				if !aa.closing[x] && !x.privateWindow() {
					w = x
					break
				}
			}
		}
		p.win = w
	}
	w := p.win
	aa.mu.Unlock()
	if w == nil {
		aa.answer(p, agentAnswer{}) // no window to ask in
		return
	}
	w.postUser(w.agentSync)
}

// answer answers p (any goroutine; the first answer wins).
func (aa *agentApp) answer(p *agentPrompt, a agentAnswer) {
	select {
	case p.reply <- a:
	default:
	}
}

// removePrompt drops p from the queue and shows the next one.
func (aa *agentApp) removePrompt(p *agentPrompt) {
	aa.mu.Lock()
	for i, x := range aa.prompts {
		if x == p {
			aa.prompts = append(aa.prompts[:i:i], aa.prompts[i+1:]...)
			break
		}
	}
	w := p.win
	aa.mu.Unlock()
	if w != nil {
		w.postUser(w.agentSync)
	}
	aa.showHead()
}

// agentSync applies the agent state to the window (UI goroutine): the
// bar (the page area shrinks or grows), the prompt to show.
func (b *Browser) agentSync() {
	aa := b.ag.aa
	if aa == nil {
		return
	}
	v, p := aa.view(b)
	if v.live != b.ag.v.live {
		b.ag.v = v
		b.ag.hover, b.ag.press = "", ""
		b.updateChromeHeight()
		b.resizePage()
	}
	if p != b.ag.prompt {
		b.ag.prompt = p
		if p != nil {
			p.shownAt = time.Now()
			time.AfterFunc(agentPromptGuard+20*time.Millisecond, func() { b.post(func() { b.dirtyCh = true }) })
			b.closePopup() // menus close under a modal prompt
		}
		b.dirtyCh, b.dirtyPg = true, true
	}
	if v != b.ag.v {
		b.ag.v = v
		b.dirtyCh = true
	}
	if !v.live && b.ag.pill {
		b.dirtyPg = true
	}
}

// promptGuarded reports whether p still ignores input.
func (p *agentPrompt) promptGuarded() bool {
	return p.shownAt.IsZero() || time.Since(p.shownAt) < agentPromptGuard
}

// activatePrompt presses control i of the prompt shown in b.
func (b *Browser) activatePrompt(p *agentPrompt, i int) {
	aa := b.ag.aa
	switch {
	case i >= 0 && i < len(p.opts):
		p.opts[i].on = !p.opts[i].on
		b.dirtyCh = true
	case i == p.denyIdx():
		aa.answer(p, agentAnswer{})
	case i == p.allowIdx():
		a := agentAnswer{allow: true}
		if p.kind == promptApprove {
			a.scopes = agent.Scopes{agent.ScopeInspect: true, agent.ScopeInteract: true}
			for _, o := range p.opts {
				if o.on {
					for _, s := range o.scopes {
						a.scopes[s] = true
					}
				}
			}
		}
		aa.answer(p, a)
	}
}

// promptKey handles a key while a prompt is shown (every key is
// consumed: the prompt is modal for the window).
func (b *Browser) promptKey(p *agentPrompt, e platform.KeyEvent) {
	if !e.Down || p.promptGuarded() {
		return
	}
	n := p.controls()
	switch e.Key {
	case "Escape":
		b.activatePrompt(p, p.denyIdx())
	case "Tab":
		d := 1
		if e.Mods.Shift() {
			d = n - 1
		}
		p.focus = (p.focus + d) % n
	case "ArrowDown", "ArrowRight":
		p.focus = (p.focus + 1) % n
	case "ArrowUp", "ArrowLeft":
		p.focus = (p.focus + n - 1) % n
	case "Enter", " ":
		b.activatePrompt(p, p.focus)
	default:
		if e.Text == " " {
			b.activatePrompt(p, p.focus)
		}
	}
	b.dirtyCh = true
}

// promptMouse handles the mouse while a prompt is shown (consumed).
func (b *Browser) promptMouse(p *agentPrompt, e platform.MouseEvent) {
	l := b.promptLayout(p)
	pt := b.devPt(e.X, e.Y)
	hit := -1
	for i, r := range l.ctrls {
		if r.Contains(pt) {
			hit = i
		}
	}
	if hit != p.hover {
		p.hover = hit
		b.dirtyCh = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft && !p.promptGuarded() {
			p.press = hit
		} else {
			p.press = -1
		}
	case platform.MouseUp:
		pr := p.press
		p.press = -1
		if e.Button == platform.ButtonLeft && pr >= 0 && pr == hit && !p.promptGuarded() {
			p.focus = hit
			b.activatePrompt(p, hit)
		}
	}
	b.pressBtn = ""
}

type promptLayout struct {
	box   geom.Rect
	title []string
	lines []agentLine
	ctrls []geom.Rect // options..., deny, allow
	foot  geom.Rect   // countdown
}

type agentLine struct {
	s   string
	dim bool
	y   float64
}

// promptLayout lays out p in chrome px.
func (b *Browser) promptLayout(p *agentPrompt) promptLayout {
	pt := b.painter(nil)
	var l promptLayout
	w := math.Min(agentPromptW, b.uiW()-24)
	x0 := (b.uiW() - w) / 2
	inner := w - 2*dialogPad
	var title string
	var body []agentLine
	add := func(s string, dim bool) {
		for _, ln := range wrapDialogText(pt, s, inner) {
			body = append(body, agentLine{s: ln, dim: dim})
		}
	}
	if p.kind == promptApprove {
		title = "Allow an AI agent to control this browser?"
		who := p.client
		if p.version != "" {
			who += " " + p.version
		}
		add("Agent: "+who, false)
		add("This name is reported by the agent itself and is not verified.", true)
		if p.remote != "" {
			add("Connection from "+p.remote+" (this computer)", true)
		}
		add("If you allow it, the agent can read pages and navigate, click and type in the tabs it opens, until you press Stop in the bar below the toolbar.", false)
		add("Also allow:", false)
	} else {
		title = p.client + " wants to " + p.scopeText()
		if p.why != "" {
			add("For: "+p.why, true)
		}
		add("The agent's name is self-reported and not verified.", true)
	}
	l.title = wrapDialogText(pt, title, inner)
	if len(l.title) > 3 {
		l.title = l.title[:3]
	}
	h := dialogPad + float64(len(l.title))*22 + 8 + float64(len(body))*agentRowH
	if p.kind == promptApprove {
		h += float64(len(p.opts)) * agentCheckH
	}
	h += 16 + dialogBtnH + dialogPad
	y0 := math.Max(16, (b.uiH()-h)/3)
	if y0+h > b.uiH()-8 {
		y0 = math.Max(8, b.uiH()-8-h)
	}
	l.box = geom.RectXYWH(x0, y0, w, h)
	y := y0 + dialogPad + float64(len(l.title))*22 + 8
	for i := range body {
		body[i].y = y
		y += agentRowH
	}
	l.lines = body
	if p.kind == promptApprove {
		for range p.opts {
			l.ctrls = append(l.ctrls, geom.RectXYWH(x0+dialogPad, y+2, inner, agentCheckH-4))
			y += agentCheckH
		}
	}
	y += 16
	right := x0 + w - dialogPad
	allowW := dialogBtnW
	if p.kind == promptElevate {
		allowW = 170
	}
	allow := geom.RectXYWH(right-allowW, y, allowW, dialogBtnH)
	deny := geom.RectXYWH(allow.Min.X-10-dialogBtnW, y, dialogBtnW, dialogBtnH)
	l.ctrls = append(l.ctrls, deny, allow)
	l.foot = geom.RectXYWH(x0+dialogPad, y, deny.Min.X-x0-dialogPad-8, dialogBtnH)
	return l
}

// paintPrompt draws the prompt over the whole window.
func (b *Browser) paintPrompt(p *agentPrompt) {
	pt := b.painter(b.buf)
	pt.rect(geom.RectXYWH(0, 0, b.uiW(), b.uiH()), colScrim)
	l := b.promptLayout(p)
	pt.round(l.box.Inset(-3, -3, -3, -3), 11, colAgent) // agent colour frame: chrome, not page
	pt.round(l.box, 8, colField)
	x := l.box.Min.X + dialogPad
	inner := l.box.W() - 2*dialogPad
	y := l.box.Min.Y + dialogPad
	for _, s := range l.title {
		base := pt.baseline(y, 22)
		pt.text(s, x, base, inner, colText)
		pt.text(s, x+0.45, base, inner, colText) // faux bold
		y += 22
	}
	for _, ln := range l.lines {
		c := colText
		if ln.dim {
			c = colTextDim
		}
		pt.text(ln.s, x, pt.baseline(ln.y, agentRowH), inner, c)
	}
	guarded := p.promptGuarded()
	for i, o := range p.opts {
		r := l.ctrls[i]
		if p.hover == i && !guarded {
			pt.round(r.Inset(-4, 0, -4, 0), 4, colHover)
		}
		box := geom.RectXYWH(r.Min.X, r.Min.Y+(r.H()-14)/2, 14, 14)
		if o.on {
			pt.round(box, 2, colFocus)
			pt.line(box.Min.X+3, box.Min.Y+7, box.Min.X+6, box.Min.Y+10.5, 1.8, colField)
			pt.line(box.Min.X+6, box.Min.Y+10.5, box.Min.X+11, box.Min.Y+3.5, 1.8, colField)
		} else {
			pt.strokeRound(box, 2, 1.2, colIcon)
		}
		pt.text(o.label, box.Max.X+8, pt.baseline(r.Min.Y, r.H()), r.W()-22, colText)
		if p.focus == i {
			pt.strokeRound(r.Inset(-4, 0, -4, 0), 4, 2, colFocusRing)
		}
	}
	left := time.Until(p.deadline)
	if left < 0 {
		left = 0
	}
	secs := int(left.Round(time.Second) / time.Second)
	foot := "Denied automatically in " + strconv.Itoa(secs/60) + ":" + twoDigits(secs%60)
	pt.text(foot, l.foot.Min.X, pt.baseline(l.foot.Min.Y, l.foot.H()), l.foot.W(), colTextDim)
	button := func(i int, label string, primary bool) {
		r := l.ctrls[i]
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		if guarded {
			pt.c.Save()
			pt.c.SetGlobalAlpha(0.5)
		}
		pt.round(r, 4, bg)
		if !primary {
			pt.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if p.hover == i && !guarded {
			pt.round(r, 4, colHover)
		}
		lw := pt.measure(label)
		pt.text(label, r.Min.X+(r.W()-lw)/2, pt.baseline(r.Min.Y, r.H()), r.W(), fg)
		if guarded {
			pt.c.Restore()
		}
		if p.focus == i {
			pt.strokeRound(r.Inset(-3, -3, -3, -3), 6, 2, colFocusRing)
		}
	}
	allow := "Allow"
	if p.kind == promptElevate {
		allow = "Allow for this session"
	}
	button(p.denyIdx(), "Deny", false)
	button(p.allowIdx(), allow, true)
}

func twoDigits(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// ---------------------------------------------------------------------------
// Bar

// agentBarShown reports whether the bar is part of the chrome.
func (b *Browser) agentBarShown() bool { return b.ag.v.live }

// agentBarUIH is the bar's share of the chrome height (chrome px).
func (b *Browser) agentBarUIH() float64 {
	if b.agentBarShown() {
		return agentBarH
	}
	return 0
}

// agentBarRect is the bar in chrome px: the bottom of the chrome, right
// above the page.
func (b *Browser) agentBarRect() geom.Rect {
	return geom.RectXYWH(0, b.chromeUIH()-agentBarH, b.uiW(), agentBarH)
}

// agentBarButtons returns the Activity and Stop buttons of the bar.
func (b *Browser) agentBarButtons(p *painter) (act, stop geom.Rect) {
	r := b.agentBarRect()
	sw := p.measure("Stop") + 2*agentBtnPad
	aw := p.measure("Activity") + 2*agentBtnPad
	stop = geom.RectXYWH(r.Max.X-8-sw, r.Min.Y+3, sw, r.H()-6)
	act = geom.RectXYWH(stop.Min.X-6-aw, r.Min.Y+3, aw, r.H()-6)
	return act, stop
}

// agentBarText is the bar's message.
func (b *Browser) agentBarText() string {
	s := "This browser is controlled by an AI agent"
	if b.ag.v.label != "" {
		s += " (" + b.ag.v.label + ")"
	}
	n := b.ag.v.actions
	s += " · " + strconv.Itoa(n) + " action"
	if n != 1 {
		s += "s"
	}
	return s
}

// paintAgentBar draws the bar (from paintChrome).
func (b *Browser) paintAgentBar(p *painter) {
	if !b.agentBarShown() || !b.chromeShown() {
		return
	}
	r := b.agentBarRect()
	p.rect(r, colAgent)
	// diagonal stripes at the left edge: a pattern no theme uses
	p.c.Save()
	p.c.ClipRect(geom.RectXYWH(r.Min.X, r.Min.Y, 26, r.H()))
	for x := r.Min.X - r.H(); x < r.Min.X+26; x += 8 {
		var path gfx.Path
		path.MoveTo(x, r.Max.Y)
		path.LineTo(x+r.H(), r.Min.Y)
		path.LineTo(x+r.H()+4, r.Min.Y)
		path.LineTo(x+4, r.Max.Y)
		path.Close()
		p.c.Fill(&path, gfx.NonZero, colAgentStripe)
	}
	p.c.Restore()
	act, stop := b.agentBarButtons(p)
	tx := r.Min.X + 34
	base := p.baseline(r.Min.Y, r.H())
	msg := b.agentBarText()
	p.text(msg, tx, base, act.Min.X-tx-10, colAgentText)
	p.text(msg, tx+0.4, base, act.Min.X-tx-10, colAgentText)
	for _, bt := range []struct {
		r     geom.Rect
		name  string
		label string
	}{{act, "agentactivity", "Activity"}, {stop, "agentstop", "Stop"}} {
		if bt.name == "agentstop" {
			p.round(bt.r, 4, colAgentText)
			if b.ag.hover == bt.name {
				p.strokeRound(bt.r.Inset(-1.5, -1.5, -1.5, -1.5), 5, 2, colAgentStripe)
			}
			p.text(bt.label, bt.r.Min.X+agentBtnPad, p.baseline(bt.r.Min.Y, bt.r.H()), bt.r.W(), colAgent)
			continue
		}
		if b.ag.hover == bt.name {
			p.round(bt.r, 4, colAgentHover)
		}
		p.strokeRound(bt.r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colAgentText)
		p.text(bt.label, bt.r.Min.X+agentBtnPad, p.baseline(bt.r.Min.Y, bt.r.H()), bt.r.W(), colAgentText)
	}
}

// agentBarHit returns the bar button at pt (chrome px).
func (b *Browser) agentBarHit(pt geom.Point) string {
	act, stop := b.agentBarButtons(b.painter(nil))
	switch {
	case stop.Contains(pt):
		return "agentstop"
	case act.Contains(pt):
		return "agentactivity"
	}
	return ""
}

// agentBarAction runs a bar button.
func (b *Browser) agentBarAction(name string) {
	switch name {
	case "agentstop":
		if aa := b.ag.aa; aa != nil {
			go aa.stopAll() // closes connections: off the UI goroutine
		}
	case "agentactivity":
		b.openSettings("about:settings#agent-control")
	}
}

// agentMouse handles the mouse for the prompt (modal) and the bar. True
// if consumed. Called first by handleMouse.
func (b *Browser) agentMouse(e platform.MouseEvent) bool {
	aa := b.ag.aa
	if aa == nil {
		return false
	}
	if e.Kind == platform.MouseDown {
		aa.noteInput(b)
	}
	if p := b.ag.prompt; p != nil {
		b.promptMouse(p, e)
		return true
	}
	if !b.agentBarShown() || !b.chromeShown() {
		return false
	}
	pt := b.devPt(e.X, e.Y)
	in := b.agentBarRect().Contains(pt) && e.Kind != platform.MouseLeave
	if b.pressBtn != "" && b.pressBtn != "agentbar" {
		in = false // a press that started elsewhere (page, address bar)
	}
	hit := ""
	if in {
		hit = b.agentBarHit(pt)
	}
	if hit != b.ag.hover {
		b.ag.hover = hit
		b.dirtyCh = true
	}
	if !in {
		if b.pressBtn == "agentbar" && e.Kind == platform.MouseUp {
			b.pressBtn, b.ag.press = "", ""
		}
		return false
	}
	if b.hoverBtn != "" {
		b.hoverBtn = ""
		b.dirtyCh = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft {
			b.pressBtn, b.ag.press = "agentbar", hit
		}
	case platform.MouseUp:
		pr := b.ag.press
		b.pressBtn, b.ag.press = "", ""
		if e.Button == platform.ButtonLeft && pr != "" && pr == hit {
			b.agentBarAction(hit)
		}
	}
	b.updateCursor()
	return true
}

// agentKey handles keys while a prompt is shown. True if consumed.
// Called first by handleKey.
func (b *Browser) agentKey(e platform.KeyEvent) bool {
	aa := b.ag.aa
	if aa == nil {
		return false
	}
	if e.Down {
		aa.noteInput(b)
	}
	if p := b.ag.prompt; p != nil {
		b.promptKey(p, e)
		return true
	}
	return false
}

// agentPreRender makes the whole window repaint while a prompt is shown
// (the prompt's scrim covers everything; painting it over a partly
// repainted frame would darken the rest twice).
func (b *Browser) agentPreRender() {
	if b.ag.prompt != nil {
		b.dirtyPg, b.dirtyCh = true, true
	}
}

// paintAgentOverlay draws the fullscreen indicator and the prompt over
// the window (end of render) and returns the window area to present.
func (b *Browser) paintAgentOverlay(dirty image.Rectangle) image.Rectangle {
	var out image.Rectangle
	b.ag.pill = false
	if b.ag.v.live && b.fullscreen && b.buf != nil {
		// fullscreen hides the chrome: a compact indicator stays on top
		p := b.painter(b.buf)
		s := "Controlled by an AI agent · press Esc, then Stop"
		w := math.Min(p.measure(s)+28, b.uiW()-16)
		r := geom.RectXYWH(8, 8, w, agentPillH)
		p.round(r, agentPillH/2, colAgent)
		p.text(s, r.Min.X+14, p.baseline(r.Min.Y, r.H()), r.W()-28, colAgentText)
		out = out.Union(b.devRect(r))
		b.ag.pill = true
	}
	if p := b.ag.prompt; p != nil && b.buf != nil {
		b.paintPrompt(p)
		out = out.Union(b.buf.Rect)
	}
	return out
}

func (b *Browser) devRect(r geom.Rect) image.Rectangle {
	dr := image.Rect(int(r.Min.X*b.scale)-1, int(r.Min.Y*b.scale)-1, int(math.Ceil(r.Max.X*b.scale))+1, int(math.Ceil(r.Max.Y*b.scale))+1)
	if b.buf != nil {
		dr = dr.Intersect(b.buf.Rect)
	}
	return dr
}

// paintAgentTabMark marks an agent-owned tab in the strip (from
// paintTab): a violet line along its top and a dot on its icon.
func (b *Browser) paintAgentTabMark(p *painter, t *tab, r geom.Rect) {
	aa := b.ag.aa
	if aa == nil || !b.ag.v.live || !aa.ownedTab(t) {
		return
	}
	p.rect(geom.RectXYWH(r.Min.X+6, r.Min.Y, r.W()-12, 2.5), colAgent)
	ix := r.Min.X + 8
	if t.x.pinned || r.W() < titleMinW {
		ix = r.Min.X + (r.W()-16)/2
	}
	iy := r.Min.Y + (r.H()-16)/2
	var dot gfx.Path
	dot.Arc(ix+15, iy+14, 4.5, 0, 2*math.Pi, false)
	p.c.Fill(&dot, gfx.NonZero, colAgentText)
	var in gfx.Path
	in.Arc(ix+15, iy+14, 3.2, 0, 2*math.Pi, false)
	p.c.Fill(&in, gfx.NonZero, colAgent)
}

// ---------------------------------------------------------------------------
// Accessibility: the bar (a toolbar with its two buttons) and the prompt
// (a modal alert dialog with its checkboxes and buttons) in the chrome
// tree. Actions arrive as names "agent..." (agentChromeAction).

const (
	axAgentBar      a11y.NodeID = 40
	axAgentActivity a11y.NodeID = 41
	axAgentStop     a11y.NodeID = 42
	axAgentPrompt   a11y.NodeID = 43
	axAgentText     a11y.NodeID = 44 // prompt text
	axAgentCtrl     a11y.NodeID = 45 // prompt controls: axAgentCtrl + index (at most 12)
	agentMaxAXCtrls             = 12
)

type axBtnFunc func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node

// agentAXNodes adds the agent chrome to the chrome tree (buildChrome).
func (b *Browser) agentAXNodes(btn axBtnFunc, kids []a11y.NodeID, rest []a11y.Node, focus a11y.NodeID) ([]a11y.NodeID, []a11y.Node, a11y.NodeID) {
	if b.agentBarShown() && b.chromeShown() {
		r := b.agentBarRect()
		bar := a11y.Node{ID: axAgentBar, Parent: axWindow, Role: a11y.RoleToolbar, Name: b.agentBarText(),
			NameFrom: a11y.NameFromAttribute, States: a11y.StateShowing | a11y.StateHorizontal, Bounds: b.dev(r)}
		act, stop := b.agentBarButtons(b.painter(nil))
		a := btn(axAgentActivity, "agentactivity", "Agent activity", true, act)
		s := btn(axAgentStop, "agentstop", "Stop the AI agent", true, stop)
		a.Parent, s.Parent = axAgentBar, axAgentBar
		bar.Children = []a11y.NodeID{axAgentActivity, axAgentStop}
		kids = append(kids, axAgentBar)
		rest = append(rest, bar, a, s)
	}
	p := b.ag.prompt
	if p == nil {
		return kids, rest, focus
	}
	l := b.promptLayout(p)
	title := strings.Join(l.title, " ")
	var body []string
	for _, ln := range l.lines {
		body = append(body, ln.s)
	}
	dlg := a11y.Node{ID: axAgentPrompt, Parent: axWindow, Role: a11y.RoleAlertDialog, Name: title, NameFrom: a11y.NameFromAttribute,
		Description: strings.Join(body, " "), States: a11y.StateShowing | a11y.StateModal, Bounds: b.dev(l.box)}
	txt := a11y.Node{ID: axAgentText, Parent: axAgentPrompt, Role: a11y.RoleStaticText, Name: strings.Join(body, " "),
		NameFrom: a11y.NameFromContents, States: a11y.StateShowing, Bounds: b.dev(l.box)}
	dlg.Children = append(dlg.Children, axAgentText)
	nodes := []a11y.Node{dlg, txt}
	for i, r := range l.ctrls {
		if i >= agentMaxAXCtrls {
			break
		}
		id := axAgentCtrl + a11y.NodeID(i)
		var n a11y.Node
		switch {
		case i < len(p.opts):
			n = btn(id, "agentprompt"+strconv.Itoa(i), p.opts[i].label, true, r)
			n.Role = a11y.RoleCheckBox
			n.States |= a11y.StateCheckable
			if p.opts[i].on {
				n.States |= a11y.StateChecked
			}
		case i == p.denyIdx():
			n = btn(id, "agentprompt"+strconv.Itoa(i), "Deny", true, r)
		default:
			label := "Allow"
			if p.kind == promptElevate {
				label = "Allow for this session"
			}
			n = btn(id, "agentprompt"+strconv.Itoa(i), label, true, r)
		}
		n.Parent = axAgentPrompt
		if p.focus == i {
			n.States |= a11y.StateFocused
			focus = id
		}
		dlg.Children = append(dlg.Children, id)
		nodes = append(nodes, n)
	}
	nodes[0] = dlg
	kids = append(kids, axAgentPrompt)
	rest = append(rest, nodes...)
	return kids, rest, focus
}

// agentChromeAction runs an assistive technology's press on agent chrome
// (activateChrome). The prompt's input guard applies.
func (b *Browser) agentChromeAction(name string) {
	if strings.HasPrefix(name, "agentprompt") {
		p := b.ag.prompt
		i, err := strconv.Atoi(strings.TrimPrefix(name, "agentprompt"))
		if p == nil || err != nil || i < 0 || i >= p.controls() || p.promptGuarded() {
			return
		}
		p.focus = i
		b.activatePrompt(p, i)
		return
	}
	if b.ag.prompt == nil && b.agentBarShown() {
		b.agentBarAction(name)
	}
}
