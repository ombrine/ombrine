package webapi

// MediaRecorder and BlobEvent (MediaStream Recording), over the Go
// recorder in media/recorder (encoding and WebM muxing off the page
// loop). Exposed in every window that has MediaStream.
//
// Chromium's behaviour is the model (checked against Chromium 156):
//
//   - the constructor keeps the mimeType as written and computes the
//     bitrates (bitsPerSecond: 10 % audio clamped to 5..510 kb/s, the rest
//     video, at least 75 kb/s; else 128 kb/s and 2.5 Mb/s defaults);
//   - start() checks the state, then that the stream has tracks, then that
//     the type can record them (NotSupportedError "There was an error
//     starting the MediaRecorder."); the state becomes "recording" at
//     once;
//   - every event is dispatched from a task; "start" fires (and mimeType
//     becomes the resolved "video/webm;codecs=vp8,opus") with the first
//     data written, which also happens when requestData() or stop() run
//     before any media was encoded; pause/resume queue their events at
//     once; stop and errors queue [error,] dataavailable, stop;
//   - adding or removing a track of the stream stops the recording with
//     an ErrorEvent whose error is an InvalidModificationError; the end
//     of every track stops it without error.
//
// stop() is asynchronous here: the recorder first encodes what it has
// queued (a few ms), then the final dataavailable and stop events are
// queued. Events of a new recording (start() right after stop()) wait
// until the previous recording's stop event is queued, so the order is
// Chromium's.

import (
	"math"
	"time"

	"browser/dom"
	"browser/js"
	"browser/media/mstream"
	"browser/media/recorder"
)

// maxRecorderSessions bounds the recordings of one MediaRecorder that are
// still finishing (start/stop in a loop); past it start() fails.
const maxRecorderSessions = 16

// maxDeferredEvents bounds the events a later recording queues while the
// previous one finishes.
const maxDeferredEvents = 256

const (
	recInactive  = "inactive"
	recRecording = "recording"
	recPaused    = "paused"
)

// mediaRecorderObj is the host of a MediaRecorder object.
type mediaRecorderObj struct {
	Target
	w        *Window
	obj      *js.Object
	stream   *jsStream
	mime     string
	spec     recorder.Spec
	videoBps int
	audioBps int
	constant bool
	kfDur    time.Duration
	kfCount  int
	state    string
	cur      *recSession   // the current (or last) recording
	sessions []*recSession // recordings whose stop event is not queued yet, oldest first
}

// recSession is one recording (start to stop).
type recSession struct {
	m          *mediaRecorderObj
	r          *recorder.Recorder
	format     recorder.Format
	firstWrite bool
	// muxed: the page loop has handled the recorder's first data event.
	// Bytes the recorder muxes in parallel reach the page only through
	// such a task (as in Chromium), so requestData() in the task that
	// called start() gets an empty Blob, whatever the scheduling.
	muxed    bool
	stopping bool
	finished bool
	errName  string
	errMsg   string
	firstAt  time.Time
	sliceAt  time.Time
	deferred []func()
}

// installMediaRecorder defines MediaRecorder and BlobEvent (after
// installMediaCapture).
func (w *Window) installMediaRecorder() {
	if w.wk != nil || w.doc == nil || w.classes["MediaStream"] == nil || w.classes["MediaRecorder"] != nil {
		return
	}
	w.installBlobEvent()
	const ctorPfx = "Failed to construct 'MediaRecorder': "
	mr := w.DefineClass("MediaRecorder", "EventTarget", func(c *Call) js.Value {
		if len(c.Args) < 1 {
			c.TypeError(ctorPfx+"1 argument required, but only %d present.", len(c.Args))
		}
		s := w.jsStreamOf(c.Arg(0))
		if s == nil {
			c.TypeError(ctorPfx + "parameter 1 is not of type 'MediaStream'.")
		}
		m := &mediaRecorderObj{w: w, obj: c.This.Object(), stream: s, state: recInactive}
		w.parseRecorderOptions(c, m, c.Arg(1), ctorPfx)
		m.SetJSObject(m.obj)
		m.obj.SetHost(m)
		return js.Undefined
	}, 1)
	h := func(c *Call) *mediaRecorderObj { return HostAs[*mediaRecorderObj](c) }
	mr.Static("isTypeSupported", 1, func(c *Call) js.Value {
		if len(c.Args) < 1 {
			c.TypeError("Failed to execute 'isTypeSupported' on 'MediaRecorder': 1 argument required, but only 0 present.")
		}
		return Bool(recorder.IsTypeSupportedFor(c.Str(0), w.noPlatformVideo()))
	})
	mr.Getter("stream", func(c *Call) js.Value { return h(c).stream.obj.Value() })
	mr.Getter("mimeType", func(c *Call) js.Value { return Str(h(c).mime) })
	mr.Getter("state", func(c *Call) js.Value { return Str(h(c).state) })
	mr.Getter("videoBitsPerSecond", func(c *Call) js.Value { return Int(h(c).videoBps) })
	mr.Getter("audioBitsPerSecond", func(c *Call) js.Value { return Int(h(c).audioBps) })
	mr.Getter("audioBitrateMode", func(c *Call) js.Value {
		if h(c).constant {
			return Str("constant")
		}
		return Str("variable")
	})
	mr.Method("start", 0, func(c *Call) js.Value {
		m := h(c)
		var ts uint32
		if c.Has(0) {
			ts = c.ULong(0)
		}
		m.start(c, time.Duration(ts)*time.Millisecond)
		return js.Undefined
	})
	mr.Method("stop", 0, func(c *Call) js.Value {
		m := h(c)
		if m.state != recInactive {
			m.stopRecording(m.cur, "", "")
		}
		return js.Undefined
	})
	mr.Method("pause", 0, func(c *Call) js.Value {
		m := h(c)
		m.checkActive(c, "pause")
		if m.state == recPaused {
			return js.Undefined
		}
		m.state = recPaused
		m.cur.r.Pause()
		m.queueEvent(m.cur, "pause")
		return js.Undefined
	})
	mr.Method("resume", 0, func(c *Call) js.Value {
		m := h(c)
		m.checkActive(c, "resume")
		if m.state == recRecording {
			return js.Undefined
		}
		m.state = recRecording
		m.cur.r.Resume()
		m.queueEvent(m.cur, "resume")
		return js.Undefined
	})
	mr.Method("requestData", 0, func(c *Call) js.Value {
		m := h(c)
		m.checkActive(c, "requestData")
		s := m.cur
		var data []byte
		if s.muxed {
			data = s.r.Take()
		}
		m.writeData(s, data, true, "", "")
		return js.Undefined
	})
	mr.Handlers("start", "stop", "dataavailable", "pause", "resume", "error")
}

// parseRecorderOptions reads MediaRecorderOptions (members in IDL order)
// and computes the bitrates as Chromium does.
func (w *Window) parseRecorderOptions(c *Call, m *mediaRecorderObj, v js.Value, pfx string) {
	const intMax = math.MaxInt32
	m.videoBps, m.audioBps = 2500000, 128000
	if v.IsNullish() {
		return
	}
	o := v.Object()
	if o == nil {
		c.TypeError("%sThe provided value is not of type 'MediaRecorderOptions'.", pfx)
	}
	ulong := func(x js.Value) int { return int(min(uint32(toUint32(w.toNum(x))), intMax)) }
	if x := c.Get(o, "audioBitrateMode"); !x.IsUndefined() {
		switch mode := w.toStr(x); mode {
		case "constant":
			m.constant = true
		case "variable":
		default:
			c.TypeError("%sFailed to read the 'audioBitrateMode' property from 'MediaRecorderOptions': The provided value '%s' is not a valid enum value of type BitrateMode.", pfx, mode)
		}
	}
	audioV, hasAudio := c.Get(o, "audioBitsPerSecond"), false
	audioBps := 0
	if !audioV.IsUndefined() {
		audioBps, hasAudio = ulong(audioV), true
	}
	bitsV := c.Get(o, "bitsPerSecond")
	mime := ""
	if x := c.Get(o, "mimeType"); !x.IsUndefined() {
		mime = w.toStr(x)
	}
	videoV, hasVideo := c.Get(o, "videoBitsPerSecond"), false
	videoBps := 0
	if !videoV.IsUndefined() {
		videoBps, hasVideo = ulong(videoV), true
	}
	kfCountV := c.Get(o, "videoKeyFrameIntervalCount")
	kfDurV := c.Get(o, "videoKeyFrameIntervalDuration")
	if !kfCountV.IsUndefined() {
		m.kfCount = int(toUint32(w.toNum(kfCountV)))
	}
	if !kfDurV.IsUndefined() {
		d := w.toNum(kfDurV)
		if d != d || d < 0 {
			d = 0
		}
		m.kfDur = time.Duration(min(d, 1e9)) * time.Millisecond
	}
	spec, ok := recorder.ParseFor(mime, w.noPlatformVideo())
	if !ok {
		c.DOMError("NotSupportedError", pfx+"Failed to initialize native MediaRecorder the type provided ("+mime+") is not supported.")
	}
	if !kfCountV.IsUndefined() && !kfDurV.IsUndefined() {
		c.DOMError("NotSupportedError", pfx+"Both videoKeyFrameIntervalDuration and videoKeyFrameIntervalCount can't be specified.")
	}
	m.mime, m.spec = mime, spec
	if !bitsV.IsUndefined() {
		overall := ulong(bitsV)
		m.audioBps = max(5000, min(overall/10, 510000))
		m.videoBps = 0
		if overall >= m.audioBps {
			m.videoBps = overall - m.audioBps
		}
		m.videoBps = max(m.videoBps, 75000)
		return
	}
	if hasVideo {
		m.videoBps = videoBps
	}
	if hasAudio {
		m.audioBps = audioBps
	}
}

func (m *mediaRecorderObj) checkActive(c *Call, op string) {
	if m.state == recInactive {
		c.DOMError("InvalidStateError", "Failed to execute '"+op+"' on 'MediaRecorder': The MediaRecorder's state is 'inactive'.")
	}
}

// start implements MediaRecorder.start.
func (m *mediaRecorderObj) start(c *Call, timeslice time.Duration) {
	const pfx = "Failed to execute 'start' on 'MediaRecorder': "
	if m.state != recInactive {
		c.DOMError("InvalidStateError", pfx+"The MediaRecorder's state is '"+m.state+"'.")
	}
	hasVideo, hasAudio := false, false
	for _, t := range m.stream.s.Tracks() {
		switch t.Kind() {
		case mstream.Video:
			hasVideo = true
		case mstream.Audio:
			hasAudio = true
		}
	}
	if !hasVideo && !hasAudio {
		c.DOMError("NotSupportedError", pfx+"The MediaRecorder cannot start becausethere are no audio or video tracks available.")
	}
	f, err := m.spec.Resolve(hasVideo, hasAudio)
	if err != nil || len(m.sessions) >= maxRecorderSessions {
		c.DOMError("NotSupportedError", pfx+"There was an error starting the MediaRecorder.")
	}
	s := &recSession{m: m, format: f}
	w := m.w
	cfg := recorder.Config{Format: f, AudioBitrate: m.audioBps, VideoBitrate: m.videoBps, ConstantAudioBitrate: m.constant,
		KeyFrameInterval: m.kfDur, KeyFrameCount: m.kfCount, Timeslice: timeslice, Done: w.ctx.Done(),
		NoPlatformVideo: w.noPlatformVideo()}
	r, err := recorder.Start(m.stream.s, cfg, func(ev recorder.Event) {
		w.Post("mediarecorder", func() { m.handle(s, ev) })
	})
	if err != nil {
		c.DOMError("NotSupportedError", pfx+"There was an error starting the MediaRecorder.")
	}
	s.r = r
	m.cur = s
	m.sessions = append(m.sessions, s)
	m.state = recRecording
}

// queueEvent queues a simple event of recording s.
func (m *mediaRecorderObj) queueEvent(s *recSession, typ string) {
	m.queue(s, func() { m.w.FireEvent(m, typ, false, false) })
}

// queue runs fire from a task: now when s is the oldest unfinished
// recording, else once the recordings before it finished.
func (m *mediaRecorderObj) queue(s *recSession, fire func()) {
	if len(m.sessions) > 0 && m.sessions[0] != s {
		if len(s.deferred) < maxDeferredEvents {
			s.deferred = append(s.deferred, fire)
		}
		return
	}
	m.w.Post("mediarecorder", fire)
}

// writeData is Chromium's MediaRecorder::WriteData: the first write
// fires "start" and fixes the mimeType; a last-in-slice write fires
// "dataavailable" with the data gathered (an empty Blob when none).
func (m *mediaRecorderObj) writeData(s *recSession, data []byte, last bool, errName, errMsg string) {
	now := time.Now()
	if !s.firstWrite {
		s.firstWrite, s.firstAt, s.sliceAt = true, now, now
		m.mime = s.format.MimeType
		m.queueEvent(s, "start")
	}
	if errName != "" {
		w := m.w
		m.queue(s, func() {
			ed := &EventData{Message: errMsg, Values: map[string]js.Value{"error": w.newDOMException(errName, errMsg)}}
			w.FireEventData(m, "error", "ErrorEvent", false, false, ed)
		})
	}
	if !last {
		return
	}
	if len(data) > 0 && cap(data) > len(data)+len(data)/4 {
		data = append([]byte(nil), data...) // do not pin the muxer's spare capacity
	}
	if len(data) > 0 {
		if _, ok := m.w.netBudget().chargeBuf(data, false); !ok {
			data = nil
			if !s.stopping && m.cur == s && m.state != recInactive {
				defer m.stopRecording(s, "UnknownError", "The recorded data does not fit in the page's memory budget.")
			}
		}
	}
	typ := normalizeBlobType(m.mime)
	tc := float64(s.sliceAt.Sub(s.firstAt)) / float64(time.Millisecond)
	s.sliceAt = now
	w := m.w
	m.queue(s, func() {
		blob := w.newBlob(&blobData{data: data, typ: typ})
		w.FireEventData(m, "dataavailable", "BlobEvent", false, false,
			&EventData{Values: map[string]js.Value{"data": blob, "timecode": Num(tc)}})
	})
}

// stopRecording is Chromium's StopRecording: the state becomes inactive
// at once; the final data, the error (if any) and stop are queued when
// the recorder has flushed (EventStopped).
func (m *mediaRecorderObj) stopRecording(s *recSession, errName, errMsg string) {
	if s == nil || s != m.cur || m.state == recInactive || s.stopping {
		return
	}
	m.state = recInactive
	s.stopping, s.errName, s.errMsg = true, errName, errMsg
	s.r.Stop()
}

// finish queues the last events of s and lets the next recording's
// events through.
func (m *mediaRecorderObj) finish(s *recSession, errName, errMsg string) {
	if s.finished {
		return
	}
	s.finished = true
	m.writeData(s, s.r.Take(), true, errName, errMsg)
	m.queueEvent(s, "stop")
	for i, x := range m.sessions {
		if x == s {
			m.sessions = append(m.sessions[:i:i], m.sessions[i+1:]...)
			break
		}
	}
	if len(m.sessions) > 0 {
		next := m.sessions[0]
		for _, fn := range next.deferred {
			m.w.Post("mediarecorder", fn)
		}
		next.deferred = nil
	}
}

// handle processes a recorder event on the page loop.
func (m *mediaRecorderObj) handle(s *recSession, ev recorder.Event) {
	if s.finished {
		return
	}
	switch ev.Kind {
	case recorder.EventFirstData:
		s.muxed = true
		if !s.firstWrite {
			m.writeData(s, nil, false, "", "")
		}
	case recorder.EventData:
		s.muxed = true
		if !s.stopping {
			m.writeData(s, s.r.Take(), true, "", "")
		}
	case recorder.EventTracksAdded:
		m.stopRecording(s, "InvalidModificationError", "Tracks in MediaStream were added.")
	case recorder.EventTracksRemoved:
		m.stopRecording(s, "InvalidModificationError", "Tracks in MediaStream were removed.")
	case recorder.EventEnded:
		m.stopRecording(s, "", "")
	case recorder.EventStopped:
		m.finish(s, s.errName, s.errMsg)
	case recorder.EventError:
		// the recorder stopped working: no EventStopped follows
		if m.cur == s && m.state != recInactive {
			m.state = recInactive
		}
		s.stopping = true
		s.r.Stop()
		name, msg := s.errName, s.errMsg
		if name == "" {
			name, msg = "UnknownError", "The MediaRecorder failed: "+ev.Err.Error()
		}
		m.finish(s, name, msg)
	}
}

// ---------------------------------------------------------------- BlobEvent

func (w *Window) installBlobEvent() {
	if w.classes["BlobEvent"] != nil {
		return
	}
	be := w.DefineClass("BlobEvent", "Event", func(c *Call) js.Value {
		const pfx = "Failed to construct 'BlobEvent': "
		if len(c.Args) < 2 {
			c.TypeError(pfx+"2 arguments required, but only %d present.", len(c.Args))
		}
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = "BlobEvent"
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		e.Detail = d
		dict := c.Arg(1).Object()
		if dict == nil && !c.Arg(1).IsNullish() {
			c.TypeError(pfx + "The provided value is not of type 'BlobEventInit'.")
		}
		w.initEventDict(c, e, dict)
		dv, tv := js.Undefined, js.Undefined
		if dict != nil {
			dv = c.Get(dict, "data")
			tv = c.Get(dict, "timecode")
		}
		if dv.IsUndefined() {
			c.TypeError(pfx + "Failed to read the 'data' property from 'BlobEventInit': Required member is undefined.")
		}
		if _, ok := blobOf(dv); !ok {
			c.TypeError(pfx + "Failed to read the 'data' property from 'BlobEventInit': Failed to convert value to 'Blob'.")
		}
		tc := math.NaN()
		if !tv.IsUndefined() {
			tc = w.toNum(tv)
			if math.IsNaN(tc) || math.IsInf(tc, 0) {
				c.TypeError(pfx + "Failed to read the 'timecode' property from 'BlobEventInit': The provided double value is non-finite.")
			}
		}
		d.setValue("data", dv)
		d.setValue("timecode", Num(tc))
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 2)
	val := func(c *Call, name string) js.Value {
		if d := eventData(HostAs[*dom.Event](c)); d != nil {
			return d.value(name)
		}
		return js.Undefined
	}
	be.Getter("data", func(c *Call) js.Value { return val(c, "data") })
	be.Getter("timecode", func(c *Call) js.Value {
		if v := val(c, "timecode"); !v.IsUndefined() {
			return v
		}
		return Num(math.NaN())
	})
}
