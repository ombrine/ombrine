package webapi

// Media Source Extensions bindings: MediaSource (and ManagedMediaSource),
// SourceBuffer, SourceBufferList, URL.createObjectURL(mediaSource).
// The byte stream and coded frame processing live in media/mse.

import (
	"math"
	"runtime"
	"slices"
	"sync"
	"time"
	"weak"

	"browser/dom"
	"browser/js"
	"browser/media"
	"browser/media/mse"
	"browser/media/pipeline"
	"browser/media/support"
)

type mediaSource struct {
	Target
	w          *Window
	readyState string
	duration   float64
	buffers    []*sourceBuffer
	el         *mediaEl
	url        string
	live       *media.Range
	started    bool
	managed    bool
	preMeta    int // duration changes before the element had metadata
	streaming  bool
	listObj    *sbList
	activeObj  *sbList
	obj        *js.Object
}

type sourceBuffer struct {
	Target
	w        *Window
	ms       *mediaSource
	sb       *mse.SourceBuffer
	updating bool
	removed  bool
	opGen    int
	mode     string
	obj      *js.Object
	audioTL  js.Value
	videoTL  js.Value
}

type sbList struct {
	Target
	ms     *mediaSource
	active bool
}

func (l *sbList) items() []*sourceBuffer {
	if !l.active {
		return l.ms.buffers
	}
	// every SourceBuffer with an enabled/selected track is active; all of
	// ours are (the first audio and video tracks are used)
	var out []*sourceBuffer
	for _, b := range l.ms.buffers {
		if b.sb.FirstInitReceived() {
			out = append(out, b)
		}
	}
	return out
}

// media source object URLs (window-scoped: a MediaSource can only be
// attached in the realm that created it)
var msURLs = struct {
	sync.Mutex
	m     map[string]*mediaSource
	perWn map[*Window]int       // live entries per creating window
	owner map[string]blobClient // storage identity of the URL's creator (revokeObjectURL, FF-2)
}{m: map[string]*mediaSource{}, perWn: map[*Window]int{}, owner: map[string]blobClient{}}

// MediaSource object URL table caps: per window, so that one page
// cannot fill the table for every other tab (security review 3, M8),
// and for the process.
const (
	maxMSURLsPerWindow = 4096
	maxMSURLs          = 1 << 18
)

// mseBudgets maps a page's netBudget (shared by its windows) to the
// memory budget of its SourceBuffers (media/mse budget.go: one budget
// for every MediaSource of the page, under a process ceiling; security
// re-audit MR-2).
var mseBudgets sync.Map // weak.Pointer[netBudget] -> *mse.Budget

func (w *Window) mseBudget() *mse.Budget {
	nb := w.netBudget()
	k := weak.Make(nb)
	if b, ok := mseBudgets.Load(k); ok {
		return b.(*mse.Budget)
	}
	b, loaded := mseBudgets.LoadOrStore(k, mse.NewBudget())
	if !loaded {
		// the entry goes when the page's netBudget is collected
		runtime.AddCleanup(nb, func(k weak.Pointer[netBudget]) { mseBudgets.Delete(k) }, k)
	}
	return b.(*mse.Budget)
}

func lookupMediaSourceURL(u string) *mediaSource {
	msURLs.Lock()
	defer msURLs.Unlock()
	return msURLs.m[u]
}

// registerMediaSourceURL implements createObjectURL(mediaSource).
func (w *Window) registerMediaSourceURL(ms *mediaSource) string {
	u := "blob:" + w.effOrigin().Serialize() + "/" + newUUID()
	msURLs.Lock()
	if len(msURLs.m) < maxMSURLs && msURLs.perWn[ms.w] < maxMSURLsPerWindow {
		msURLs.m[u] = ms
		msURLs.perWn[ms.w]++
		msURLs.owner[u] = w.blobClient() // network_blob.go
	}
	msURLs.Unlock()
	if w.blobURLs == nil {
		w.blobURLs = map[string]bool{}
	}
	w.blobURLs[u] = true
	ms.url = u
	return u
}

// revokeMediaSourceURL drops a MediaSource object URL unconditionally:
// trusted window teardown only (revokeOwnBlobURLs). Script revocation
// goes through revokeMediaSourceURLFor.
func revokeMediaSourceURL(u string) {
	msURLs.Lock()
	revokeMediaSourceURLLocked(u)
	msURLs.Unlock()
}

// revokeMediaSourceURLFor implements URL.revokeObjectURL for a
// MediaSource URL: only a caller with the creator's storage identity
// (origin, profile namespace, storage partition) revokes it; any other
// call is ignored, as in Chromium (Firefox audit FF-2). Reports whether
// u named a MediaSource URL the caller may revoke.
func revokeMediaSourceURLFor(u string, c blobClient) bool {
	msURLs.Lock()
	defer msURLs.Unlock()
	if msURLs.m[u] == nil || !blobClientMatches(msURLs.owner[u], c) {
		return false
	}
	revokeMediaSourceURLLocked(u)
	return true
}

// revokeMediaSourceURLLocked removes an entry. msURLs locked.
func revokeMediaSourceURLLocked(u string) {
	if ms := msURLs.m[u]; ms != nil {
		delete(msURLs.m, u)
		delete(msURLs.owner, u)
		if msURLs.perWn[ms.w]--; msURLs.perWn[ms.w] <= 0 {
			delete(msURLs.perWn, ms.w)
		}
	}
}

func (ms *mediaSource) fire(name string) {
	w := ms.w
	w.Post("media", func() { w.FireEvent(ms, name, false, false) })
}

func (ms *mediaSource) durationValue() float64 {
	return ms.duration
}

func (ms *mediaSource) anyUpdating() bool {
	for _, b := range ms.buffers {
		if b.updating {
			return true
		}
	}
	return false
}

// attachMediaSource attaches ms to the element (resource fetch of a
// MediaSource object URL or srcObject).
func (m *mediaEl) attachMediaSource(ms *mediaSource) {
	if ms.readyState != "closed" || ms.el != nil {
		m.sourceFailure("MEDIA_ELEMENT_ERROR: Format error")
		return
	}
	ms.el = m
	m.ms = ms
	m.player = m.newPlayer(cleanProv())
	ms.readyState = "open"
	ms.started = false
	ms.fire("sourceopen")
}

// detach runs when the element stops using ms.
func (ms *mediaSource) detach() {
	if ms.el == nil {
		return
	}
	ms.el = nil
	ms.readyState = "closed"
	ms.duration = math.NaN()
	ms.started = false
	for _, b := range ms.buffers {
		b.removed = true
		b.updating = false
		b.opGen++
		b.sb.Release() // its frames go: the page budget gets them back
	}
	ms.buffers = nil
	ms.fire("sourceclose")
}

// reopen moves an ended MediaSource back to open (append/remove/mode
// changes after endOfStream).
func (ms *mediaSource) reopen() {
	if ms.readyState != "ended" {
		return
	}
	ms.readyState = "open"
	for _, b := range ms.buffers {
		b.sb.SetEOS(false)
	}
	ms.fire("sourceopen")
}

// buffered implements the HTMLMediaElement buffered for MSE: the
// intersection of the active source buffers' ranges.
func (ms *mediaSource) buffered() media.Ranges {
	act := ms.activeObjItems()
	if len(act) == 0 {
		return nil
	}
	ended := ms.readyState == "ended"
	var highest time.Duration
	for _, b := range act {
		if e := b.sb.Buffered(false).End(); e > highest {
			highest = e
		}
	}
	out := media.Ranges{{Start: 0, End: highest}}
	for _, b := range act {
		r := b.sb.Buffered(ended)
		if ended && len(r) > 0 {
			r = append(media.Ranges(nil), r...)
			r[len(r)-1].End = highest
		}
		out = out.Intersect(r)
	}
	return out
}

func (ms *mediaSource) activeObjItems() []*sourceBuffer {
	l := &sbList{ms: ms, active: true}
	return l.items()
}

func (ms *mediaSource) seekable() media.Ranges {
	if math.IsNaN(ms.duration) {
		return nil
	}
	if math.IsInf(ms.duration, 1) {
		b := ms.buffered()
		if ms.live != nil {
			lr := media.Ranges{*ms.live}
			if len(b) == 0 {
				return lr
			}
			return media.Ranges{{Start: min(ms.live.Start, b[0].Start), End: max(ms.live.End, b.End())}}
		}
		if len(b) == 0 {
			return nil
		}
		return media.Ranges{{Start: 0, End: b.End()}}
	}
	return media.Ranges{{Start: 0, End: secDur(ms.duration)}}
}

// setDuration runs the duration change algorithm.
func (ms *mediaSource) setDuration(d float64) {
	if sameFloat(ms.duration, d) {
		return
	}
	ms.duration = d
	if el := ms.el; el != nil {
		if el.player != nil {
			el.player.SetDuration(durFromSeconds(d))
		}
		if el.readyState >= haveMetadata {
			el.duration = d
			el.fire("durationchange")
		} else if ms.preMeta < 4 {
			// Chromium fires a durationchange for each change made
			// before the metadata events (init segment duration, media
			// beyond it), ahead of loadedmetadata
			ms.preMeta++
		}
	}
}

func durFromSeconds(d float64) time.Duration {
	if math.IsInf(d, 1) || d > 1e9 {
		return pipeline.DurationInf
	}
	if math.IsNaN(d) || d < 0 {
		return 0
	}
	return time.Duration(d * float64(time.Second))
}

// maybeStart hands the track buffers to the player once every
// SourceBuffer received its first initialization segment (Chromium:
// the pipeline initializes then, and HAVE_METADATA follows).
func (ms *mediaSource) maybeStart() {
	el := ms.el
	if el == nil || el.player == nil || ms.started || len(ms.buffers) == 0 {
		return
	}
	for _, b := range ms.buffers {
		if !b.sb.FirstInitReceived() {
			return
		}
	}
	var vtb, atb *mse.TrackBuffer
	for _, b := range ms.buffers {
		for _, tb := range b.sb.TrackBuffers() {
			switch tb.Kind() {
			case media.KindVideo:
				if vtb == nil {
					vtb = tb
				}
			case media.KindAudio:
				if atb == nil {
					atb = tb
				}
			}
		}
	}
	ms.started = true
	var vr, ar pipeline.Reader
	var vc, ac *media.Track
	if vtb != nil {
		vr, vc = vtb.NewReader(), vtb.Config()
	}
	if atb != nil {
		ar, ac = atb.NewReader(), atb.Config()
	}
	el.player.Attach(vr, vc, ar, ac, durFromSeconds(ms.duration))
}

// endOfStream runs the end of stream algorithm.
func (ms *mediaSource) endOfStream(errName string) {
	ms.readyState = "ended"
	ms.fire("sourceended")
	switch errName {
	case "":
		var highest time.Duration
		for _, b := range ms.buffers {
			if e := b.sb.HighestEnd(); e > highest {
				highest = e
			}
		}
		for _, b := range ms.buffers {
			b.sb.SetEOS(true)
		}
		if highest > 0 {
			ms.setDuration(highest.Seconds())
		}
	case "network":
		if el := ms.el; el != nil {
			if el.readyState == haveNothing {
				el.queue(func() { el.sourceFailure("MEDIA_ELEMENT_ERROR: Format error") })
			} else {
				el.queue(func() { el.fatalError(pipeline.ErrNetwork, "PIPELINE_ERROR_NETWORK") })
			}
		}
	case "decode":
		ms.endOfStreamError("decode")
	}
}

func (ms *mediaSource) endOfStreamError(kind string) {
	ms.readyState = "ended"
	if el := ms.el; el != nil && el.err == nil {
		if el.readyState == haveNothing {
			el.queue(func() { el.sourceFailure("CHUNK_DEMUXER_ERROR_APPEND_FAILED") })
		} else {
			el.queue(func() {
				if el.err == nil {
					el.fatalError(pipeline.ErrDecode, "PIPELINE_ERROR_DECODE")
				}
			})
		}
	}
}

func (w *Window) installMediaSource() {
	if w.classes["EventTarget"] == nil {
		return
	}
	list := w.DefineClass("SourceBufferList", "EventTarget", nil, 0)
	list.Getter("length", func(c *Call) js.Value { return Int(len(HostAs[*sbList](c).items())) })
	list.Handlers("addsourcebuffer", "removesourcebuffer")

	sbc := w.DefineClass("SourceBuffer", "EventTarget", nil, 0)
	sbh := func(c *Call) *sourceBuffer { return HostAs[*sourceBuffer](c) }
	checkUsable := func(c *Call, b *sourceBuffer, what string) {
		if b.removed {
			c.DOMError("InvalidStateError", "Failed to "+what+": This SourceBuffer has been removed from the parent media source.")
		}
		if b.updating {
			c.DOMError("InvalidStateError", "Failed to "+what+": This SourceBuffer is still processing an 'appendBuffer' or 'remove' operation.")
		}
	}
	sbc.Prop("mode", func(c *Call) js.Value { return Str(sbh(c).mode) }, func(c *Call, v js.Value) {
		b := sbh(c)
		s := w.toStr(v)
		if s != "segments" && s != "sequence" {
			return // invalid enum values are ignored
		}
		checkUsable(c, b, "set the 'mode' property on 'SourceBuffer'")
		if s == "segments" && b.sb.GenerateTimestamps() {
			c.TypeError("Failed to set the 'mode' property on 'SourceBuffer': The mode value provided (segments) is invalid for a byte stream format that uses generated timestamps.")
		}
		b.ms.reopen()
		b.mode = s
		if s == "sequence" {
			b.sb.SetMode(mse.ModeSequence)
		} else {
			b.sb.SetMode(mse.ModeSegments)
		}
	})
	sbc.Getter("updating", func(c *Call) js.Value { return Bool(sbh(c).updating) })
	sbc.Getter("buffered", func(c *Call) js.Value {
		b := sbh(c)
		if b.removed {
			c.DOMError("InvalidStateError", "Failed to read the 'buffered' property from 'SourceBuffer': This SourceBuffer has been removed from the parent media source.")
		}
		return w.newTimeRanges(b.sb.Buffered(b.ms.readyState == "ended"))
	})
	sbc.Prop("timestampOffset", func(c *Call) js.Value { return Num(sbh(c).sb.TimestampOffset.Seconds()) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'timestampOffset' property on 'SourceBuffer': The provided double value is non-finite.")
		}
		b := sbh(c)
		checkUsable(c, b, "set the 'timestampOffset' property on 'SourceBuffer'")
		b.ms.reopen()
		b.sb.SetTimestampOffset(secDurSigned(f)) // saturating (1e20 wrapped negative)
	})
	sbc.Prop("appendWindowStart", func(c *Call) js.Value { return Num(sbh(c).sb.AppendWindowStart.Seconds()) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'appendWindowStart' property on 'SourceBuffer': The provided double value is non-finite.")
		}
		b := sbh(c)
		checkUsable(c, b, "set the 'appendWindowStart' property on 'SourceBuffer'")
		d := secDur(f)
		if f < 0 || d >= b.sb.AppendWindowEnd {
			c.TypeError("Failed to set the 'appendWindowStart' property on 'SourceBuffer': The value provided (%s) is outside the range [0, %s).", formsNum(f), formsNum(winEnd(b.sb.AppendWindowEnd)))
		}
		b.sb.AppendWindowStart = d
	})
	sbc.Prop("appendWindowEnd", func(c *Call) js.Value { return Num(winEnd(sbh(c).sb.AppendWindowEnd)) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) {
			c.TypeError("Failed to set the 'appendWindowEnd' property on 'SourceBuffer': The value provided is NaN.")
		}
		b := sbh(c)
		checkUsable(c, b, "set the 'appendWindowEnd' property on 'SourceBuffer'")
		d := mse.Infinity
		if !math.IsInf(f, 1) {
			d = secDur(f)
		}
		if d <= b.sb.AppendWindowStart {
			c.TypeError("Failed to set the 'appendWindowEnd' property on 'SourceBuffer': The value provided (%s) is less than or equal to the minimum value (%s).", formsNum(f), formsNum(b.sb.AppendWindowStart.Seconds()))
		}
		b.sb.AppendWindowEnd = d
	})
	sbc.Getter("audioTracks", func(c *Call) js.Value { return sbh(c).audioTL })
	sbc.Getter("videoTracks", func(c *Call) js.Value { return sbh(c).videoTL })
	sbc.Getter("textTracks", func(c *Call) js.Value { return w.emptyTextTrackList() })
	sbc.Handlers("updatestart", "update", "updateend", "error", "abort")
	sbc.Method("appendBuffer", 1, func(c *Call) js.Value {
		c.Need(1)
		data, ok := w.bufferSourceBytes(c.Arg(0))
		if !ok {
			c.TypeError("Failed to execute 'appendBuffer' on 'SourceBuffer': The provided value is not of type '(ArrayBuffer or ArrayBufferView)'.")
		}
		b := sbh(c)
		checkUsable(c, b, "execute 'appendBuffer' on 'SourceBuffer'")
		if el := b.ms.el; el != nil && el.err != nil {
			c.DOMError("InvalidStateError", "Failed to execute 'appendBuffer' on 'SourceBuffer': The HTMLMediaElement.error attribute is not null.")
		}
		b.ms.reopen()
		// per-SourceBuffer quota, then the page's budget (reserved
		// until the append ran or was cancelled)
		if err := b.sb.PrepareAppend(len(data)); err != nil {
			c.DOMError("QuotaExceededError", "Failed to execute 'appendBuffer' on 'SourceBuffer': The SourceBuffer is full, and cannot free space to append additional buffers.")
		}
		buf := append([]byte(nil), data...)
		b.updating = true
		b.opGen++
		gen := b.opGen
		w.Post("media", func() {
			if b.opGen != gen {
				b.sb.CancelAppend(len(buf))
				return
			}
			w.FireEvent(b, "updatestart", false, false)
			w.Post("media", func() {
				if b.opGen != gen {
					b.sb.CancelAppend(len(buf))
					return
				}
				b.runAppend(buf)
			})
		})
		return js.Undefined
	})
	sbc.Method("abort", 0, func(c *Call) js.Value {
		b := sbh(c)
		if b.removed {
			c.DOMError("InvalidStateError", "Failed to execute 'abort' on 'SourceBuffer': This SourceBuffer has been removed from the parent media source.")
		}
		if b.ms.readyState != "open" {
			c.DOMError("InvalidStateError", "Failed to execute 'abort' on 'SourceBuffer': The parent media source's readyState is not 'open'.")
		}
		if b.updating {
			b.opGen++
			b.updating = false
			w.Post("media", func() {
				w.FireEvent(b, "abort", false, false)
				w.FireEvent(b, "updateend", false, false)
			})
		}
		b.sb.Abort()
		return js.Undefined
	})
	sbc.Method("remove", 2, func(c *Call) js.Value {
		c.Need(2)
		start, end := c.Num(0), c.Num(1)
		b := sbh(c)
		checkUsable(c, b, "execute 'remove' on 'SourceBuffer'")
		d := b.ms.duration
		if math.IsNaN(d) {
			c.TypeError("Failed to execute 'remove' on 'SourceBuffer': The MediaSource's duration is NaN.")
		}
		if math.IsNaN(start) || start < 0 || start > d {
			c.TypeError("Failed to execute 'remove' on 'SourceBuffer': The start provided (%s) is outside the range [0, %s].", formsNum(start), formsNum(d))
		}
		if math.IsNaN(end) || end <= start {
			c.TypeError("Failed to execute 'remove' on 'SourceBuffer': The end value provided (%s) must be greater than the start value provided (%s).", formsNum(end), formsNum(start))
		}
		b.ms.reopen()
		b.updating = true
		b.opGen++
		gen := b.opGen
		st, en := secDur(start), mse.Infinity
		if !math.IsInf(end, 1) {
			en = secDur(end)
		}
		w.Post("media", func() {
			if b.opGen != gen {
				return
			}
			w.FireEvent(b, "updatestart", false, false)
			w.Post("media", func() {
				if b.opGen != gen {
					return
				}
				b.sb.Remove(st, en)
				b.updating = false
				w.FireEvent(b, "update", false, false)
				w.FireEvent(b, "updateend", false, false)
				if el := b.ms.el; el != nil {
					el.update()
				}
			})
		})
		return js.Undefined
	})
	sbc.Method("changeType", 1, func(c *Call) js.Value {
		c.Need(1)
		t := c.Str(0)
		if t == "" {
			c.TypeError("Failed to execute 'changeType' on 'SourceBuffer': The type provided is empty.")
		}
		b := sbh(c)
		checkUsable(c, b, "execute 'changeType' on 'SourceBuffer'")
		if !support.IsTypeSupportedFor(t, w.noPlatformVideo()) {
			c.DOMError("NotSupportedError", "Failed to execute 'changeType' on 'SourceBuffer': Changing to the type provided ('"+t+"') is not supported.")
		}
		b.ms.reopen()
		f, essence, codecs := support.MSEContainer(t)
		b.sb.ChangeType(essence, codecs, f)
		if b.sb.GenerateTimestamps() {
			b.mode = "sequence"
		}
		return js.Undefined
	})

	ctor := func(managed bool) Fn {
		return func(c *Call) js.Value {
			ms := &mediaSource{w: w, readyState: "closed", duration: math.NaN(), managed: managed}
			ms.obj = c.This.Object()
			ms.SetJSObject(ms.obj)
			c.This.Object().SetHost(ms)
			return js.Undefined
		}
	}
	msc := w.DefineClass("MediaSource", "EventTarget", ctor(false), 0)
	msh := func(c *Call) *mediaSource { return HostAs[*mediaSource](c) }
	listOf := func(ms *mediaSource, active bool) js.Value {
		p := &ms.listObj
		if active {
			p = &ms.activeObj
		}
		if *p == nil {
			l := &sbList{ms: ms, active: active}
			o := w.NewList(list, l, &ListHooks{
				Length: func() int { return len(l.items()) },
				Item:   func(i int) js.Value { return l.items()[i].obj.Value() },
			})
			l.SetJSObject(o)
			*p = l
		}
		return (*p).JSObject().Value()
	}
	msc.Getter("sourceBuffers", func(c *Call) js.Value { return listOf(msh(c), false) })
	msc.Getter("activeSourceBuffers", func(c *Call) js.Value { return listOf(msh(c), true) })
	msc.Getter("readyState", func(c *Call) js.Value { return Str(msh(c).readyState) })
	msc.Prop("duration", func(c *Call) js.Value { return Num(msh(c).duration) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		ms := msh(c)
		if math.IsNaN(f) || f < 0 {
			c.TypeError("Failed to set the 'duration' property on 'MediaSource': The value provided (%s) is negative.", formsNum(f))
		}
		if ms.readyState != "open" {
			c.DOMError("InvalidStateError", "Failed to set the 'duration' property on 'MediaSource': The MediaSource's readyState is not 'open'.")
		}
		if ms.anyUpdating() {
			c.DOMError("InvalidStateError", "Failed to set the 'duration' property on 'MediaSource': The 'updating' attribute is true on one or more of this MediaSource's SourceBuffers.")
		}
		var highest time.Duration
		for _, b := range ms.buffers {
			if e := b.sb.HighestEnd(); e > highest {
				highest = e
			}
		}
		if !math.IsInf(f, 1) && secDur(f) < highest {
			c.DOMError("InvalidStateError", "Failed to set the 'duration' property on 'MediaSource': Setting duration below highest presentation timestamp of any buffered coded frames is disallowed. Instead, first do asynchronous remove(newDuration, oldDuration) on all sourceBuffers, where newDuration < oldDuration.")
		}
		ms.setDuration(f)
	})
	msc.Handlers("sourceopen", "sourceended", "sourceclose")
	msc.Method("addSourceBuffer", 1, func(c *Call) js.Value {
		c.Need(1)
		t := c.Str(0)
		ms := msh(c)
		if t == "" {
			c.TypeError("Failed to execute 'addSourceBuffer' on 'MediaSource': The type provided is empty.")
		}
		if !support.IsTypeSupportedFor(t, w.noPlatformVideo()) {
			c.DOMError("NotSupportedError", "Failed to execute 'addSourceBuffer' on 'MediaSource': The type provided ('"+t+"') is unsupported.")
		}
		if ms.readyState != "open" {
			c.DOMError("InvalidStateError", "Failed to execute 'addSourceBuffer' on 'MediaSource': The MediaSource's readyState is not 'open'.")
		}
		if len(ms.buffers) >= mse.MaxSourceBuffers || ms.started {
			c.DOMError("QuotaExceededError", "Failed to execute 'addSourceBuffer' on 'MediaSource': This MediaSource has reached the limit of SourceBuffer objects it can handle. No additional SourceBuffer objects may be added.")
		}
		f, essence, codecs := support.MSEContainer(t)
		b := &sourceBuffer{w: w, ms: ms, sb: mse.New(essence, codecs, f), mode: "segments"}
		b.sb.SetBudget(w.mseBudget())
		if b.sb.GenerateTimestamps() {
			b.mode = "sequence"
		}
		b.audioTL = w.emptyTrackList("AudioTrackList")
		b.videoTL = w.emptyTrackList("VideoTrackList")
		b.sb.Now = func() time.Duration {
			if ms.el != nil {
				return secDur(ms.el.position())
			}
			return 0
		}
		b.sb.OnInit = func(first bool, tracks []*media.Track, d time.Duration) {
			if first && math.IsNaN(ms.duration) {
				if d > 0 {
					ms.setDuration(d.Seconds())
				} else {
					ms.setDuration(math.Inf(1))
				}
			}
			if first {
				ms.maybeStart()
			}
		}
		o := w.rt.NewHostObject(sbc.JS, b)
		b.obj = o
		b.SetJSObject(o)
		ms.buffers = append(ms.buffers, b)
		l := listOf(ms, false)
		w.Post("media", func() { w.FireEvent(l.Object().Host().(*sbList), "addsourcebuffer", false, false) })
		return o.Value()
	})
	msc.Method("removeSourceBuffer", 1, func(c *Call) js.Value {
		c.Need(1)
		ms := msh(c)
		b, ok := ArgHost[*sourceBuffer](c, 0)
		if !ok {
			c.TypeError("Failed to execute 'removeSourceBuffer' on 'MediaSource': parameter 1 is not of type 'SourceBuffer'.")
		}
		idx := -1
		for i, x := range ms.buffers {
			if x == b {
				idx = i
			}
		}
		if idx < 0 {
			c.DOMError("NotFoundError", "Failed to execute 'removeSourceBuffer' on 'MediaSource': The SourceBuffer provided is not contained in this MediaSource.")
		}
		if b.updating {
			b.opGen++
			b.updating = false
			w.Post("media", func() {
				w.FireEvent(b, "abort", false, false)
				w.FireEvent(b, "updateend", false, false)
			})
		}
		ms.buffers = slices.Delete(ms.buffers, idx, idx+1)
		b.removed = true
		b.sb.Release() // its frames go: the page budget gets them back
		l := listOf(ms, false)
		w.Post("media", func() { w.FireEvent(l.Object().Host().(*sbList), "removesourcebuffer", false, false) })
		return js.Undefined
	})
	msc.Method("endOfStream", 0, func(c *Call) js.Value {
		ms := msh(c)
		errName := ""
		if c.Has(0) {
			errName = c.Str(0)
			if errName != "network" && errName != "decode" {
				c.TypeError("Failed to execute 'endOfStream' on 'MediaSource': The provided value '%s' is not a valid enum value of type EndOfStreamError.", errName)
			}
		}
		if ms.readyState != "open" {
			c.DOMError("InvalidStateError", "Failed to execute 'endOfStream' on 'MediaSource': The MediaSource's readyState is not 'open'.")
		}
		if ms.anyUpdating() {
			c.DOMError("InvalidStateError", "Failed to execute 'endOfStream' on 'MediaSource': The 'updating' attribute is true on one or more of this MediaSource's SourceBuffers.")
		}
		ms.endOfStream(errName)
		return js.Undefined
	})
	msc.Method("setLiveSeekableRange", 2, func(c *Call) js.Value {
		c.Need(2)
		ms := msh(c)
		s, e := c.Num(0), c.Num(1)
		if ms.readyState != "open" {
			c.DOMError("InvalidStateError", "Failed to execute 'setLiveSeekableRange' on 'MediaSource': The MediaSource's readyState is not 'open'.")
		}
		if math.IsNaN(s) || math.IsNaN(e) || s < 0 || s > e {
			c.TypeError("Failed to execute 'setLiveSeekableRange' on 'MediaSource': The start provided (%s) is outside the range [0, %s].", formsNum(s), formsNum(e))
		}
		ms.live = &media.Range{Start: secDur(s), End: secDur(e)}
		return js.Undefined
	})
	msc.Method("clearLiveSeekableRange", 0, func(c *Call) js.Value {
		ms := msh(c)
		if ms.readyState != "open" {
			c.DOMError("InvalidStateError", "Failed to execute 'clearLiveSeekableRange' on 'MediaSource': The MediaSource's readyState is not 'open'.")
		}
		ms.live = nil
		return js.Undefined
	})
	isTS := func(c *Call) js.Value {
		c.Need(1)
		return Bool(support.IsTypeAdvertisedFor(c.Str(0), w.noPlatformVideo()))
	}
	msc.Static("isTypeSupported", 1, isTS)
	msc.JS.Ctor().DefineAccessor("canConstructInDedicatedWorker", w.Func("get canConstructInDedicatedWorker", 0, func(c *Call) js.Value { return Bool(false) }), nil, true, true)

	mms := w.DefineClass("ManagedMediaSource", "MediaSource", ctor(true), 0)
	mms.Getter("streaming", func(c *Call) js.Value { return Bool(msh(c).streaming || msh(c).readyState == "open") })
	mms.Handlers("startstreaming", "endstreaming")
	mms.Static("isTypeSupported", 1, isTS)
	w.DefineClass("ManagedSourceBuffer", "SourceBuffer", nil, 0).Handlers("bufferedchange")
}

func winEnd(d time.Duration) float64 {
	if d == mse.Infinity {
		return math.Inf(1)
	}
	return d.Seconds()
}

// runAppend runs the buffer append algorithm (segment parser loop).
func (b *sourceBuffer) runAppend(data []byte) {
	w := b.w
	err := b.sb.Append(data)
	b.updating = false
	if err != nil {
		// append error algorithm
		b.sb.ResetParserState()
		w.FireEvent(b, "error", false, false)
		w.FireEvent(b, "updateend", false, false)
		if b.ms.readyState == "open" {
			b.ms.endOfStreamError("decode")
		}
		return
	}
	// coded frame processing: media beyond the duration extends it
	// (duration change algorithm with the group end timestamp)
	if ms := b.ms; !b.removed && !math.IsNaN(ms.duration) {
		if e := b.sb.HighestEnd(); e > 0 && e.Seconds() > ms.duration {
			ms.setDuration(e.Seconds())
		}
	}
	w.FireEvent(b, "update", false, false)
	w.FireEvent(b, "updateend", false, false)
	if el := b.ms.el; el != nil {
		el.update()
	}
}

// bufferSourceBytes returns the bytes of an ArrayBuffer or view.
func (w *Window) bufferSourceBytes(v js.Value) ([]byte, bool) { return w.bufferSource(v) }

var _ = dom.ElementNode
