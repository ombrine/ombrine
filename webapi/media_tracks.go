package webapi

// Text tracks (TextTrack, TextTrackList, TextTrackCue, VTTCue,
// TextTrackCueList, HTMLTrackElement loading of WebVTT files) and the
// audio/video track lists of media elements.

import (
	"context"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"browser/dom"
	"browser/internal/csp"
	"browser/internal/secfetch"
	"browser/js"
	"browser/media/webvtt"
	"browser/netload"
)

const (
	fkTrackEl  = "webapi.media.trackel"
	maxTracks  = 256
	maxCuesPer = webvtt.MaxCues
)

type textTrack struct {
	Target
	w          *Window
	el         *mediaEl
	kind       string
	label      string
	language   string
	id         string
	mode       string
	cues       []*vttCue
	active     []*vttCue
	trackEl    *dom.Node
	readiness  int // 0 none, 1 loading, 2 loaded, 3 error
	loadGen    int
	obj        *js.Object
	cueList    *js.Object
	activeList *js.Object
	styles     []string
}

type vttCue struct {
	Target
	w           *Window
	track       *textTrack
	c           *webvtt.Cue
	pauseOnExit bool
	obj         *js.Object
	order       int
}

type textTrackList struct {
	Target
	el     *mediaEl
	tracks []*textTrack
	obj    *js.Object
}

// plainLines returns the cue's text lines without markup.
func (c *vttCue) plainLines() []string {
	t := webvtt.PlainText(webvtt.ParseCueText(c.c.Text))
	var out []string
	for _, l := range strings.Split(t, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

func (l *textTrackList) removeSourceTracks(w *Window) {
	// tracks of the media resource (in-band) are forgotten on load; we
	// expose none, so nothing to remove
}

func (w *Window) textTracksOf(m *mediaEl) *textTrackList {
	if m.textTracks == nil {
		l := &textTrackList{el: m}
		cl := w.classes["TextTrackList"]
		o := w.NewList(cl, l, &ListHooks{
			Length: func() int { return len(l.tracks) },
			Item:   func(i int) js.Value { return l.tracks[i].obj.Value() },
		})
		l.obj = o
		l.SetJSObject(o)
		m.textTracks = l
	}
	return m.textTracks
}

func (w *Window) emptyTextTrackList() js.Value {
	l := &textTrackList{}
	o := w.NewList(w.classes["TextTrackList"], l, &ListHooks{Length: func() int { return 0 }})
	l.SetJSObject(o)
	return o.Value()
}

type trackListHost struct{ Target }

func (w *Window) emptyTrackList(class string) js.Value {
	cl := w.classes[class]
	if cl == nil {
		return js.Undefined
	}
	h := &trackListHost{}
	o := w.NewList(cl, h, &ListHooks{Length: func() int { return 0 }})
	h.SetJSObject(o)
	return o.Value()
}

func (w *Window) newTextTrack(m *mediaEl, kind, label, lang string) *textTrack {
	t := &textTrack{w: w, el: m, kind: kind, label: label, language: lang, mode: "hidden"}
	o := w.rt.NewHostObject(w.classes["TextTrack"].JS, t)
	t.obj = o
	t.SetJSObject(o)
	return t
}

func (t *textTrack) cueListValue(active bool) js.Value {
	w := t.w
	p := &t.cueList
	get := func() []*vttCue { return t.cues }
	if active {
		p = &t.activeList
		get = func() []*vttCue { return t.active }
	}
	if *p == nil {
		host := &cueListHost{get: get}
		*p = w.NewList(w.classes["TextTrackCueList"], host, &ListHooks{
			Length: func() int { return len(get()) },
			Item:   func(i int) js.Value { return get()[i].obj.Value() },
		})
	}
	return (*p).Value()
}

type cueListHost struct{ get func() []*vttCue }

func (w *Window) newCue(c *webvtt.Cue) *vttCue {
	cue := &vttCue{w: w, c: c}
	o := w.rt.NewHostObject(w.classes["VTTCue"].JS, cue)
	cue.obj = o
	cue.SetJSObject(o)
	return cue
}

var cueSeq int

func (t *textTrack) addCue(c *vttCue) {
	if c.track != nil && c.track != t {
		c.track.removeCue(c)
	}
	if len(t.cues) >= maxCuesPer {
		return
	}
	c.track = t
	c.SetParent(t)
	cueSeq++
	c.order = cueSeq
	t.cues = append(t.cues, c)
	t.sortCues()
	if t.el != nil {
		t.el.updateCues()
	}
}

func (t *textTrack) sortCues() {
	sort.SliceStable(t.cues, func(i, j int) bool {
		a, b := t.cues[i].c, t.cues[j].c
		if a.Start != b.Start {
			return a.Start < b.Start
		}
		if a.End != b.End {
			return a.End > b.End
		}
		return t.cues[i].order < t.cues[j].order
	})
}

func (t *textTrack) removeCue(c *vttCue) bool {
	for i, x := range t.cues {
		if x == c {
			t.cues = slices.Delete(t.cues, i, i+1)
			c.track = nil
			if t.el != nil {
				t.el.updateCues()
			}
			return true
		}
	}
	return false
}

func (t *textTrack) setMode(w *Window, mode string) {
	if t.mode == mode {
		return
	}
	t.mode = mode
	if mode != "disabled" && t.trackEl != nil && t.readiness == 0 {
		t.load()
	}
	if t.el != nil {
		t.el.updateCues()
		t.el.repaint()
		if l := t.el.textTracks; l != nil {
			w.Post("media", func() { w.FireEvent(l, "change", false, false) })
		}
	}
}

// trackInserted creates the TextTrack of a <track> child.
func (m *mediaEl) trackInserted(n *dom.Node) {
	w := m.w
	l := w.textTracksOf(m)
	if t, ok := n.UserData(fkTrackEl).(*textTrack); ok && t.w == w {
		for _, x := range l.tracks {
			if x == t {
				return
			}
		}
		t.el = m
		l.tracks = append(l.tracks, t)
		return
	}
	if len(l.tracks) >= maxTracks {
		return
	}
	t := w.trackForElement(n)
	t.el = m
	l.tracks = append(l.tracks, t)
	w.Post("media", func() {
		w.FireEventData(l, "addtrack", "TrackEvent", false, false, &EventData{Values: map[string]js.Value{"track": t.obj.Value()}})
	})
	// honor default: the first default subtitles/captions track shows
	if n.HasAttribute("default") {
		mode := "showing"
		if t.kind == "metadata" || t.kind == "chapters" || t.kind == "descriptions" {
			mode = "hidden"
		}
		for _, x := range l.tracks {
			if x != t && x.mode == "showing" && (x.kind == t.kind || mode == "showing") {
				mode = "hidden"
			}
		}
		t.mode = ""
		t.setMode(w, mode)
	}
}

func trackKind(n *dom.Node) string {
	k, _ := n.GetAttribute("kind")
	switch k = strings.ToLower(strings.TrimSpace(k)); k {
	case "subtitles", "captions", "descriptions", "chapters", "metadata":
		return k
	case "":
		return "subtitles"
	}
	return "metadata"
}

func (w *Window) trackForElement(n *dom.Node) *textTrack {
	if t, ok := n.UserData(fkTrackEl).(*textTrack); ok && t.w == w {
		return t
	}
	label, _ := n.GetAttribute("label")
	lang, _ := n.GetAttribute("srclang")
	t := w.newTextTrack(nil, trackKind(n), label, lang)
	t.mode = "disabled"
	t.trackEl = n
	t.id = n.ID()
	n.SetUserData(fkTrackEl, t)
	return t
}

// load fetches and parses the WebVTT file of a <track>.
func (t *textTrack) load() {
	w := t.w
	t.loadGen++
	gen := t.loadGen
	// the fetch starts in a later task (readyState stays NONE until then,
	// as in Chromium, whose track loads run from a timer)
	w.Post("media", func() {
		if t.loadGen == gen {
			t.startLoad(gen)
		}
	})
}

func (t *textTrack) startLoad(gen int) {
	w := t.w
	n := t.trackEl
	raw, ok := n.GetAttribute("src")
	t.readiness = 1
	fail := func() {
		t.readiness = 3
		w.FireEvent(n, "error", false, false)
	}
	if !ok || strings.TrimSpace(raw) == "" {
		w.Post("media", fail)
		return
	}
	u, err := w.resolveURL(raw)
	ld := w.host.Loader()
	if err != nil || ld == nil {
		w.Post("media", fail)
		return
	}
	// CSP media-src governs <track> (csp.go)
	if u = w.cspUpgrade(u); !w.cspAllowsRequest(csp.MediaSrc, u) {
		w.Post("media", fail)
		return
	}
	// the track's CORS mode comes from the media element's crossorigin
	// attribute: same-origin without it (a cross-origin track then fails
	// to load), else CORS with the matching credentials mode; always a
	// subresource of the document (initiator, top-level site)
	org := w.effOrigin()
	sr := secfetch.Request{URL: u, Dest: netload.DestEmpty, Mode: secfetch.SameOrigin, Origin: org,
		Initiator: w.docURL(), TopLevel: w.topDocURL(), InitiatorAddressSpace: w.addrSpace(),
		MaxBodySize: webvtt.MaxFileSize, CrossSiteAncestor: w.crossSiteAncestor(), ReferrerPolicy: w.docReferrerPolicy()}
	if l := w.CSPList(); !l.Empty() {
		cspSecfetch(&sr, l, csp.Request{Directive: csp.MediaSrc}, w.cspPostReport) // each redirect, before it is followed
	}
	if p := n.Parent; p != nil && isMediaNode(p) {
		if co, ok := p.GetAttribute("crossorigin"); ok {
			sr.Mode = secfetch.CORS
			if strings.EqualFold(strings.TrimSpace(co), "use-credentials") {
				sr.Credentials = secfetch.CredInclude
			}
		}
	}
	var blobBody []byte
	isBlob := strings.EqualFold(u.Scheme, "blob")
	if isBlob {
		e := lookupBlobURLFor(u.String(), w.blobClient()) // network_blob.go (FF-1)
		if e == nil {
			w.Post("media", fail)
			return
		}
		blobBody = append([]byte(nil), e.blob.data...)
	}
	ctx := w.ctx
	go func() {
		var resp *netload.Response
		var err error
		if isBlob {
			resp = &netload.Response{Status: 200, Body: blobBody}
		} else if r, e := secfetch.Fetch(ctx, ld, sr); e == nil && r != nil {
			resp = r.Response
		} else {
			err = e
		}
		w.Post("media", func() {
			if t.loadGen != gen {
				return
			}
			if err != nil || resp == nil || resp.Status < 200 || resp.Status > 299 {
				fail()
				return
			}
			f, ok := webvtt.Parse(resp.Body)
			if !ok {
				fail()
				return
			}
			t.styles = f.Styles
			for _, c := range f.Cues {
				cue := w.newCue(c)
				cue.track = t
				cue.SetParent(t)
				cueSeq++
				cue.order = cueSeq
				t.cues = append(t.cues, cue)
			}
			t.sortCues()
			t.readiness = 2
			w.FireEvent(n, "load", false, false)
			if t.el != nil {
				t.el.updateCues()
			}
		})
	}()
	_ = context.Background
}

// updateCues runs the "time marches on" steps for text track cues:
// enter/exit events at cues, cuechange at tracks, pauseOnExit.
func (m *mediaEl) updateCues() {
	if m.textTracks == nil || len(m.textTracks.tracks) == 0 {
		return
	}
	w := m.w
	t := secDur(m.position())
	var now []*vttCue
	changed := map[*textTrack]bool{}
	for _, tr := range m.textTracks.tracks {
		var act []*vttCue
		if tr.mode != "disabled" && m.readyState >= haveMetadata {
			for _, c := range tr.cues {
				if c.c.Start <= t && t < c.c.End {
					act = append(act, c)
				}
			}
		}
		if !sameCues(act, tr.active) {
			changed[tr] = true
		}
		tr.active = act
		now = append(now, act...)
	}
	old := m.cuesActive
	m.cuesActive = now
	if len(changed) == 0 {
		return
	}
	inOld := map[*vttCue]bool{}
	for _, c := range old {
		inOld[c] = true
	}
	inNew := map[*vttCue]bool{}
	for _, c := range now {
		inNew[c] = true
	}
	var exits, enters []*vttCue
	pause := false
	for _, c := range old {
		if !inNew[c] {
			exits = append(exits, c)
			if c.pauseOnExit && !m.paused && !m.seeking {
				pause = true
			}
		}
	}
	for _, c := range now {
		if !inOld[c] {
			enters = append(enters, c)
		}
	}
	if pause {
		m.pause()
	}
	repaint := false
	for tr := range changed {
		if tr.mode == "showing" {
			repaint = true
		}
	}
	w.Post("media", func() {
		for _, c := range exits {
			w.FireEvent(c, "exit", false, false)
		}
		for _, c := range enters {
			w.FireEvent(c, "enter", false, false)
		}
		for _, tr := range m.textTracks.tracks {
			if changed[tr] {
				w.FireEvent(tr, "cuechange", false, false)
				if tr.trackEl != nil {
					w.FireEvent(tr.trackEl, "cuechange", false, false)
				}
			}
		}
	})
	if repaint {
		m.repaint()
	}
}

func sameCues(a, b []*vttCue) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (w *Window) installMediaTracks(me *Class) {
	if w.classes["EventTarget"] == nil {
		return
	}
	if w.classes["TrackEvent"] == nil {
		te := w.DefineClass("TrackEvent", "Event", func(c *Call) js.Value {
			c.Need(1)
			e := dom.NewEvent(c.Str(0), false, false)
			e.Interface = "TrackEvent"
			d := &EventData{wrapper: c.This.Object(), wrapperW: w}
			e.Detail = d
			dict := c.Arg(1).Object()
			w.initEventDict(c, e, dict)
			if dict != nil {
				if v, err := dict.Get(w.rt, "track"); err == nil && !v.IsUndefined() {
					d.setValue("track", v)
				}
			}
			c.This.Object().SetHost(e)
			return js.Undefined
		}, 1)
		te.Getter("track", func(c *Call) js.Value {
			e := HostAs[*dom.Event](c)
			if d := eventData(e); d != nil {
				if v := d.value("track"); !v.IsUndefined() {
					return v
				}
			}
			return js.Null
		})
	}
	ttl := w.DefineClass("TextTrackList", "EventTarget", nil, 0)
	ttl.Getter("length", func(c *Call) js.Value { return Int(len(HostAs[*textTrackList](c).tracks)) })
	ttl.Method("getTrackById", 1, func(c *Call) js.Value {
		c.Need(1)
		id := c.Str(0)
		for _, t := range HostAs[*textTrackList](c).tracks {
			if t.id == id {
				return t.obj.Value()
			}
		}
		return js.Null
	})
	ttl.Handlers("change", "addtrack", "removetrack")
	for _, name := range []string{"AudioTrackList", "VideoTrackList"} {
		l := w.DefineClass(name, "EventTarget", nil, 0)
		l.Getter("length", func(c *Call) js.Value { return Int(0) })
		l.Method("getTrackById", 1, func(c *Call) js.Value { return js.Null })
		l.Handlers("change", "addtrack", "removetrack")
		if name == "VideoTrackList" {
			l.Getter("selectedIndex", func(c *Call) js.Value { return Int(-1) })
		}
	}

	tt := w.DefineClass("TextTrack", "EventTarget", nil, 0)
	th := func(c *Call) *textTrack { return HostAs[*textTrack](c) }
	tt.Getter("kind", func(c *Call) js.Value { return Str(th(c).kind) })
	tt.Getter("label", func(c *Call) js.Value { return Str(th(c).label) })
	tt.Getter("language", func(c *Call) js.Value { return Str(th(c).language) })
	tt.Getter("id", func(c *Call) js.Value { return Str(th(c).id) })
	tt.Getter("inBandMetadataTrackDispatchType", func(c *Call) js.Value { return Str("") })
	tt.Prop("mode", func(c *Call) js.Value { return Str(th(c).mode) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "disabled" || s == "hidden" || s == "showing" {
			th(c).setMode(w, s)
		}
	})
	tt.Getter("cues", func(c *Call) js.Value {
		t := th(c)
		if t.mode == "disabled" {
			return js.Null
		}
		return t.cueListValue(false)
	})
	tt.Getter("activeCues", func(c *Call) js.Value {
		t := th(c)
		if t.mode == "disabled" {
			return js.Null
		}
		return t.cueListValue(true)
	})
	tt.Method("addCue", 1, func(c *Call) js.Value {
		c.Need(1)
		cue, ok := ArgHost[*vttCue](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'addCue' on 'TextTrack': parameter 1 is not of type 'TextTrackCue'.")
		}
		th(c).addCue(cue)
		return js.Undefined
	})
	tt.Method("removeCue", 1, func(c *Call) js.Value {
		c.Need(1)
		cue, ok := ArgHost[*vttCue](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'removeCue' on 'TextTrack': parameter 1 is not of type 'TextTrackCue'.")
		}
		if !th(c).removeCue(cue) {
			c.DOMError("NotFoundError", "Failed to execute 'removeCue' on 'TextTrack': The specified cue is not listed in the TextTrack's list of cues.")
		}
		return js.Undefined
	})
	tt.Handlers("cuechange")

	cl := w.DefineClass("TextTrackCueList", "", nil, 0)
	cl.Getter("length", func(c *Call) js.Value { return Int(len(HostAs[*cueListHost](c).get())) })
	cl.Method("getCueById", 1, func(c *Call) js.Value {
		c.Need(1)
		id := c.Str(0)
		if id == "" {
			return js.Null
		}
		for _, x := range HostAs[*cueListHost](c).get() {
			if x.c.ID == id {
				return x.obj.Value()
			}
		}
		return js.Null
	})

	ttc := w.DefineClass("TextTrackCue", "EventTarget", nil, 0)
	ch := func(c *Call) *vttCue { return HostAs[*vttCue](c) }
	timeProp := func(get func(*webvtt.Cue) *time.Duration) (Fn, SetFn) {
		return func(c *Call) js.Value { return Num(get(ch(c).c).Seconds()) }, func(c *Call, v js.Value) {
			f := w.toNum(v)
			if math.IsNaN(f) || math.IsInf(f, 0) {
				c.TypeError("The provided double value is non-finite.")
			}
			x := ch(c)
			*get(x.c) = secDur(f)
			if x.track != nil {
				x.track.sortCues()
				if x.track.el != nil {
					x.track.el.updateCues()
				}
			}
		}
	}
	ttc.Getter("track", func(c *Call) js.Value {
		if t := ch(c).track; t != nil {
			return t.obj.Value()
		}
		return js.Null
	})
	ttc.Prop("id", func(c *Call) js.Value { return Str(ch(c).c.ID) }, func(c *Call, v js.Value) { ch(c).c.ID = w.toStr(v) })
	g, s := timeProp(func(x *webvtt.Cue) *time.Duration { return &x.Start })
	ttc.Prop("startTime", g, s)
	g, s = timeProp(func(x *webvtt.Cue) *time.Duration { return &x.End })
	ttc.Prop("endTime", g, s)
	ttc.Prop("pauseOnExit", func(c *Call) js.Value { return Bool(ch(c).pauseOnExit) }, func(c *Call, v js.Value) { ch(c).pauseOnExit = c.RT.ToBoolean(v) })
	ttc.Handlers("enter", "exit")

	vc := w.DefineClass("VTTCue", "TextTrackCue", func(c *Call) js.Value {
		c.Need(3)
		st, en := c.Num(0), c.Num(1)
		if math.IsNaN(st) || math.IsInf(st, 0) || math.IsNaN(en) || math.IsInf(en, 0) {
			c.TypeError("Failed to construct 'VTTCue': The provided double value is non-finite.")
		}
		cue := &vttCue{w: w, c: webvtt.NewCue(secDurSigned(st), secDurSigned(en), c.Str(2))}
		cue.obj = c.This.Object()
		cue.SetJSObject(cue.obj)
		c.This.Object().SetHost(cue)
		return js.Undefined
	}, 3)
	enumProp := func(name string, vals []string, get func(*webvtt.Cue) *string) {
		vc.Prop(name, func(c *Call) js.Value { return Str(*get(ch(c).c)) }, func(c *Call, v js.Value) {
			s := w.toStr(v)
			for _, x := range vals {
				if x == s {
					*get(ch(c).c) = s
					return
				}
			}
		})
	}
	vc.Prop("vertical", func(c *Call) js.Value { return Str(ch(c).c.Vertical) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "" || s == "rl" || s == "lr" {
			ch(c).c.Vertical = s
		}
	})
	vc.Prop("snapToLines", func(c *Call) js.Value { return Bool(ch(c).c.SnapToLines) }, func(c *Call, v js.Value) { ch(c).c.SnapToLines = c.RT.ToBoolean(v) })
	vc.Prop("line", func(c *Call) js.Value {
		x := ch(c).c
		if x.LineAuto {
			return Str("auto")
		}
		return Num(x.Line)
	}, func(c *Call, v js.Value) {
		x := ch(c).c
		if v.IsString() && v.StringValue() == "auto" {
			x.LineAuto = true
			return
		}
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'line' property on 'VTTCue': The provided double value is non-finite.")
		}
		x.Line, x.LineAuto = f, false
	})
	pct := func(name string, get func(*webvtt.Cue) *float64, autoFlag func(*webvtt.Cue) *bool) {
		vc.Prop(name, func(c *Call) js.Value {
			x := ch(c).c
			if autoFlag != nil && *autoFlag(x) {
				return Str("auto")
			}
			return Num(*get(x))
		}, func(c *Call, v js.Value) {
			x := ch(c).c
			if autoFlag != nil && v.IsString() && v.StringValue() == "auto" {
				*autoFlag(x) = true
				return
			}
			f := w.toNum(v)
			if math.IsNaN(f) || f < 0 || f > 100 {
				c.DOMError("IndexSizeError", "Failed to set the '"+name+"' property on 'VTTCue': The value provided ("+formsNum(f)+") is not between 0 and 100.")
			}
			*get(x) = f
			if autoFlag != nil {
				*autoFlag(x) = false
			}
		})
	}
	pct("position", func(x *webvtt.Cue) *float64 { return &x.Position }, func(x *webvtt.Cue) *bool { return &x.PositionAuto })
	pct("size", func(x *webvtt.Cue) *float64 { return &x.Size }, nil)
	enumProp("align", []string{"start", "center", "end", "left", "right"}, func(x *webvtt.Cue) *string { return &x.Align })
	// (no lineAlign/positionAlign: Chromium does not expose them; the
	// parsed settings still position the rendered cue)
	vc.Prop("region", func(c *Call) js.Value { return js.Null }, func(c *Call, v js.Value) {})
	vc.Prop("text", func(c *Call) js.Value { return Str(ch(c).c.Text) }, func(c *Call, v js.Value) { ch(c).c.Text = w.toStr(v) })
	vc.Method("getCueAsHTML", 0, func(c *Call) js.Value {
		frag := w.doc.CreateDocumentFragment()
		w.appendCueNodes(frag, webvtt.ParseCueText(ch(c).c.Text), 0)
		return w.Wrap(frag)
	})

	if trc := w.classes["HTMLTrackElement"]; trc != nil {
		for i, k := range []string{"NONE", "LOADING", "LOADED", "ERROR"} {
			trc.Const(k, float64(i))
		}
		trc.Getter("readyState", func(c *Call) js.Value {
			if t, ok := c.Node().UserData(fkTrackEl).(*textTrack); ok {
				return Int(t.readiness)
			}
			return Int(0)
		})
		trc.Getter("track", func(c *Call) js.Value { return w.trackForElement(c.Node()).obj.Value() })
	}

	me.Getter("textTracks", func(c *Call) js.Value { return w.textTracksOf(w.mediaOf(c.Node())).obj.Value() })
	me.Getter("audioTracks", func(c *Call) js.Value {
		return w.cachedObject(c.Node(), "webapi.media.audioTracks", func() js.Value { return w.emptyTrackList("AudioTrackList") })
	})
	me.Getter("videoTracks", func(c *Call) js.Value {
		return w.cachedObject(c.Node(), "webapi.media.videoTracks", func() js.Value { return w.emptyTrackList("VideoTrackList") })
	})
	me.Method("addTextTrack", 1, func(c *Call) js.Value {
		c.Need(1)
		kind := c.Str(0)
		switch kind {
		case "subtitles", "captions", "descriptions", "chapters", "metadata":
		default:
			c.TypeError("Failed to execute 'addTextTrack' on 'HTMLMediaElement': The provided value '%s' is not a valid enum value of type TextTrackKind.", kind)
		}
		m := w.mediaOf(c.Node())
		l := w.textTracksOf(m)
		if len(l.tracks) >= maxTracks {
			c.DOMError("QuotaExceededError", "Too many text tracks.")
		}
		t := w.newTextTrack(m, kind, c.StrOr(1, ""), c.StrOr(2, ""))
		t.readiness = 2
		l.tracks = append(l.tracks, t)
		w.Post("media", func() {
			w.FireEventData(l, "addtrack", "TrackEvent", false, false, &EventData{Values: map[string]js.Value{"track": t.obj.Value()}})
		})
		return t.obj.Value()
	})
}

func secDurSigned(s float64) time.Duration {
	if s < 0 {
		return -secDur(-s)
	}
	return secDur(s)
}

// appendCueNodes builds getCueAsHTML's DOM from a cue node tree.
func (w *Window) appendCueNodes(parent *dom.Node, nodes []*webvtt.Node, depth int) {
	if depth > 64 {
		return
	}
	d := w.doc
	for _, n := range nodes {
		switch n.Kind {
		case webvtt.NodeText:
			parent.AppendChild(d.CreateTextNode(n.Text))
		case webvtt.NodeTimestamp:
			if pi, err := d.CreateProcessingInstruction("timestamp", formatVTTTime(n.Time)); err == nil {
				parent.AppendChild(pi)
			}
		default:
			el := d.CreateElement(n.Tag())
			if len(n.Classes) > 0 {
				el.SetAttribute("class", strings.Join(n.Classes, " "))
			}
			switch n.Kind {
			case webvtt.NodeVoice:
				el.SetAttribute("title", n.Annotation)
			case webvtt.NodeLang:
				el.SetAttribute("lang", n.Annotation)
			}
			parent.AppendChild(el)
			w.appendCueNodes(el, n.Children, depth+1)
		}
	}
}

func formatVTTTime(d time.Duration) string {
	ms := d.Milliseconds()
	h := ms / 3600000
	m := ms / 60000 % 60
	s := ms / 1000 % 60
	r := ms % 1000
	pad := func(v int64, n int) string {
		x := strings.Repeat("0", n) + itoa64(v)
		return x[len(x)-n:]
	}
	return pad(h, 2) + ":" + pad(m, 2) + ":" + pad(s, 2) + "." + pad(r, 3)
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var b []byte
	for v > 0 {
		b = append([]byte{byte('0' + v%10)}, b...)
		v /= 10
	}
	return string(b)
}
