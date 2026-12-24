package webapi

// navigator.mediaCapabilities, navigator.mediaSession (MediaSession,
// MediaMetadata) and navigator.requestMediaKeySystemAccess (no key
// systems: always NotSupportedError, as a browser without EME CDMs).

import (
	"math"
	"mime"
	"strings"

	"browser/js"
	"browser/media/mstream"
	"browser/media/support"
)

// MediaSessionHost is an optional Host extension notified when the page's
// Media Session metadata or playback state changes (OS media overlays,
// window title badges).
type MediaSessionHost interface {
	MediaSessionChanged(title, artist, album, state string)
}

type mediaSessionState struct {
	metadata js.Value
	state    string
	handlers map[string]js.Value
	obj      *js.Object
}

type mediaMetadata struct {
	title, artist, album string
	artwork              []map[string]string
	artObj               js.Value
}

func (w *Window) installMediaMisc() {
	nav := w.classes["Navigator"]
	if nav == nil {
		return
	}
	w.installMediaCapabilities(nav)

	nav.PromiseMethod("requestMediaKeySystemAccess", 2, func(c *Call) js.Value {
		c.Need(2)
		ks := c.Str(0)
		if ks == "" {
			return w.RejectedPromise(TypeErr("Failed to execute 'requestMediaKeySystemAccess' on 'Navigator': The keySystem parameter is empty."))
		}
		return w.RejectedPromise(DOMErr("NotSupportedError", "Unsupported keySystem or supportedConfigurations."))
	})

	// Media Session
	mm := w.DefineClass("MediaMetadata", "", func(c *Call) js.Value {
		md := &mediaMetadata{}
		if o := c.Arg(0).Object(); o != nil {
			str := func(k string) string {
				v, err := o.Get(w.rt, k)
				c.Check(err)
				if v.IsUndefined() {
					return ""
				}
				return w.toStr(v)
			}
			md.title, md.artist, md.album = str("title"), str("artist"), str("album")
			if v, err := o.Get(w.rt, "artwork"); err == nil && v.Object() != nil {
				md.artwork = w.parseArtwork(c, v)
			}
		}
		c.This.Object().SetHost(md)
		return js.Undefined
	}, 0)
	mdh := func(c *Call) *mediaMetadata { return HostAs[*mediaMetadata](c) }
	strProp := func(name string, f func(*mediaMetadata) *string) {
		mm.Prop(name, func(c *Call) js.Value { return Str(*f(mdh(c))) }, func(c *Call, v js.Value) {
			*f(mdh(c)) = w.toStr(v)
			w.mediaSessionUpdate()
		})
	}
	strProp("title", func(m *mediaMetadata) *string { return &m.title })
	strProp("artist", func(m *mediaMetadata) *string { return &m.artist })
	strProp("album", func(m *mediaMetadata) *string { return &m.album })
	mm.Prop("artwork", func(c *Call) js.Value {
		md := mdh(c)
		if md.artObj.IsUndefined() || md.artObj.Object() == nil {
			var vals []js.Value
			for _, a := range md.artwork {
				o := w.rt.NewObject()
				for _, k := range []string{"src", "sizes", "type"} {
					_ = o.Set(w.rt, k, Str(a[k]))
				}
				vals = append(vals, o.Value())
			}
			arr := w.rt.NewArray(vals...)
			md.artObj = arr.Value()
		}
		return md.artObj
	}, func(c *Call, v js.Value) {
		md := mdh(c)
		md.artwork = w.parseArtwork(c, v)
		md.artObj = js.Undefined
	})

	ms := w.DefineClass("MediaSession", "", nil, 0)
	st := &mediaSessionState{metadata: js.Null, state: "none", handlers: map[string]js.Value{}}
	w.mediaSession = st
	ms.Prop("metadata", func(c *Call) js.Value { return st.metadata }, func(c *Call, v js.Value) {
		if v.IsNullish() {
			st.metadata = js.Null
		} else if o := v.Object(); o != nil {
			if _, ok := o.Host().(*mediaMetadata); !ok {
				c.TypeError("Failed to set the 'metadata' property on 'MediaSession': The provided value is not of type 'MediaMetadata'.")
			}
			st.metadata = v
		} else {
			c.TypeError("Failed to set the 'metadata' property on 'MediaSession': The provided value is not of type 'MediaMetadata'.")
		}
		w.mediaSessionUpdate()
	})
	ms.Prop("playbackState", func(c *Call) js.Value { return Str(st.state) }, func(c *Call, v js.Value) {
		s := w.toStr(v)
		if s == "none" || s == "paused" || s == "playing" {
			st.state = s
			w.mediaSessionUpdate()
		}
	})
	actions := []string{"play", "pause", "seekbackward", "seekforward", "previoustrack", "nexttrack", "skipad", "stop", "seekto",
		"togglemicrophone", "togglecamera", "hangup", "previousslide", "nextslide", "enterpictureinpicture", "voiceactivity"}
	ms.Method("setActionHandler", 2, func(c *Call) js.Value {
		c.Need(2)
		a := c.Str(0)
		ok := false
		for _, x := range actions {
			if x == a {
				ok = true
			}
		}
		if !ok {
			c.TypeError("Failed to execute 'setActionHandler' on 'MediaSession': The provided value '%s' is not a valid enum value of type MediaSessionAction.", a)
		}
		h := c.Arg(1)
		if h.IsNullish() {
			delete(st.handlers, a)
		} else if !h.IsCallable() {
			c.TypeError("Failed to execute 'setActionHandler' on 'MediaSession': The callback provided as parameter 2 is not a function.")
		} else {
			st.handlers[a] = h
		}
		return js.Undefined
	})
	ms.Method("setPositionState", 0, func(c *Call) js.Value {
		if o := c.Arg(0).Object(); o != nil {
			num := func(k string, def float64) float64 {
				v, err := o.Get(w.rt, k)
				c.Check(err)
				if v.IsUndefined() {
					return def
				}
				return w.toNum(v)
			}
			d, p, r := num("duration", math.NaN()), num("position", 0), num("playbackRate", 1)
			if math.IsNaN(d) || d < 0 {
				c.TypeError("Failed to execute 'setPositionState' on 'MediaSession': The provided duration cannot be less than zero.")
			}
			if p < 0 || p > d {
				c.TypeError("Failed to execute 'setPositionState' on 'MediaSession': The provided position cannot be greater than the duration.")
			}
			if r == 0 {
				c.TypeError("Failed to execute 'setPositionState' on 'MediaSession': The provided playbackRate cannot be equal to zero.")
			}
		}
		return js.Undefined
	})
	ms.PromiseMethod("setMicrophoneActive", 1, func(c *Call) js.Value { return w.ResolvedPromise(js.Undefined) })
	ms.PromiseMethod("setCameraActive", 1, func(c *Call) js.Value { return w.ResolvedPromise(js.Undefined) })
	msObj := w.rt.NewHostObject(ms.JS, st)
	st.obj = msObj
	nav.Getter("mediaSession", func(c *Call) js.Value { return msObj.Value() })
}

// installMediaCapabilities defines MediaCapabilities and
// navigator.mediaCapabilities on nav: Navigator in windows,
// WorkerNavigator in workers (worker_scope.go), as Chromium exposes it
// in every worker kind ([Exposed=(Window,Worker)]).
func (w *Window) installMediaCapabilities(nav *Class) {
	if nav == nil {
		return
	}
	mc := w.DefineClass("MediaCapabilities", "", nil, 0)
	info := func(c *Call, decoding bool) js.Value {
		cfg := c.Arg(0).Object()
		name := "decodingInfo"
		if !decoding {
			name = "encodingInfo"
		}
		if cfg == nil {
			return w.RejectedPromise(TypeErr("Failed to execute '%s' on 'MediaCapabilities': parameter 1 is not of type 'Media%sConfiguration'.", name, map[bool]string{true: "Decoding", false: "Encoding"}[decoding]))
		}
		get := func(o *js.Object, k string) js.Value {
			if o == nil {
				return js.Undefined
			}
			v, err := o.Get(w.rt, k)
			if err != nil {
				panic(throwSignal{err})
			}
			return v
		}
		dict, enum := "MediaDecodingConfiguration", "MediaDecodingType"
		valid := map[string]bool{"file": true, "media-source": true, "webrtc": true}
		if !decoding {
			dict, enum = "MediaEncodingConfiguration", "MediaEncodingType"
			// Chromium (156) no longer accepts "record" (a TypeError, like
			// any unknown type): pages ask MediaRecorder.isTypeSupported
			valid = map[string]bool{"webrtc": true}
		}
		tv := get(cfg, "type")
		if tv.IsUndefined() {
			return w.RejectedPromise(TypeErr("Failed to execute '%s' on 'MediaCapabilities': Failed to read the 'type' property from '%s': Required member is undefined.", name, dict))
		}
		typ := w.toStr(tv)
		if !valid[typ] {
			return w.RejectedPromise(TypeErr("Failed to execute '%s' on 'MediaCapabilities': Failed to read the 'type' property from '%s': The provided value '%s' is not a valid enum value of type %s.", name, dict, typ, enum))
		}
		vid := get(cfg, "video").Object()
		aud := get(cfg, "audio").Object()
		if vid == nil && aud == nil {
			return w.RejectedPromise(TypeErr("Failed to execute '%s' on 'MediaCapabilities': The configuration dictionary has neither |video| nor |audio| specified.", name))
		}
		supported, smooth, powerEfficient := true, true, aud != nil && vid == nil
		noPlat := w.noPlatformVideo() // hwvideo_policy.go: per-site answers
		check := func(o *js.Object, video bool) {
			if o == nil {
				return
			}
			ct := w.toStr(get(o, "contentType"))
			essence, codecs, _, ok := support.ParseType(ct)
			if !ok {
				panic(throwSignal{TypeErr("Failed to execute '%s' on 'MediaCapabilities': The provided type '%s' is not a valid MIME type.", name, ct)})
			}
			if typ != "webrtc" {
				// Chromium (156) answers supported: false (with a console
				// warning, not a TypeError) unless the type names exactly
				// one unambiguous codec: canPlayType "probably" (no
				// "avc1", "mp4a.40", codec-less "video/webm"; audio/mpeg
				// and audio/flac imply theirs) and not the legacy
				// "vp9"/"vp9.0" strings canPlayType accepts.
				if len(codecs) > 1 || support.CanPlayTypeFor(ct, noPlat) != "probably" ||
					video && len(codecs) == 1 && mcLegacyVP9(codecs[0]) {
					supported = false
				}
			}
			switch {
			case typ == "webrtc":
				// the codecs RTCRtpSender/RTCRtpReceiver.getCapabilities
				// list (what a call can negotiate)
				if !w.rtcContentTypeSupported(ct, video, !decoding) {
					supported = false
				}
				return
			case typ == "media-source":
				if !support.IsTypeSupportedFor(ct, noPlat) {
					supported = false
				}
			default:
				if support.CanPlayTypeFor(ct, noPlat) == "" {
					supported = false
				}
			}
			if video && len(codecs) == 1 {
				canon, _ := support.CanonicalCodec(codecs[0])
				width := w.toNum(get(o, "width"))
				height := w.toNum(get(o, "height"))
				fps := w.toNum(get(o, "framerate"))
				// above what our software decoders sustain, YouTube and
				// others pick a lower rendition or another codec
				if !support.SmoothFor(canon, width, height, fps, noPlat) {
					smooth = false
				}
				// a hardware/OS decoder (VA-API, Media Foundation,
				// VideoToolbox), not one of our Go decoders
				powerEfficient = support.HardwareDecodesFor(canon, noPlat)
			}
			_ = essence
		}
		check(vid, true)
		check(aud, false)
		r := w.rt.NewObject()
		_ = r.Set(w.rt, "supported", Bool(supported))
		_ = r.Set(w.rt, "smooth", Bool(supported && smooth))
		_ = r.Set(w.rt, "powerEfficient", Bool(supported && powerEfficient))
		if decoding {
			_ = r.Set(w.rt, "keySystemAccess", js.Null)
		}
		// no "configuration" member: Chromium (156) dropped it
		return w.ResolvedPromise(r.Value())
	}
	mc.PromiseMethod("decodingInfo", 1, func(c *Call) js.Value { return info(c, true) })
	mc.PromiseMethod("encodingInfo", 1, func(c *Call) js.Value { return info(c, false) })
	mcObj := w.rt.NewHostObject(mc.JS, &struct{}{})
	nav.Getter("mediaCapabilities", func(c *Call) js.Value { return mcObj.Value() })
}

// mcLegacyVP9 reports the legacy VP9 codec strings ("vp9", "vp9.0"):
// ambiguous for MediaCapabilities (no level or bit depth), as in
// Chromium, though canPlayType answers "probably" for them in WebM.
func mcLegacyVP9(e string) bool {
	e = strings.TrimSpace(e)
	return e == "vp9" || e == "vp9.0"
}

func (w *Window) parseArtwork(c *Call, v js.Value) []map[string]string {
	o := v.Object()
	if o == nil {
		return nil
	}
	lv, err := o.Get(w.rt, "length")
	c.Check(err)
	n := int(w.toNum(lv))
	if n < 0 || n > 64 {
		n = 64
	}
	var out []map[string]string
	for i := 0; i < n; i++ {
		e, err := o.Get(w.rt, itoa64(int64(i)))
		c.Check(err)
		eo := e.Object()
		if eo == nil {
			continue
		}
		a := map[string]string{}
		for _, k := range []string{"src", "sizes", "type"} {
			x, err := eo.Get(w.rt, k)
			c.Check(err)
			if !x.IsUndefined() {
				a[k] = w.toStr(x)
			}
		}
		if a["src"] == "" {
			c.TypeError("Failed to construct 'MediaMetadata': Failed to read the 'src' property from 'MediaImage': Required member is undefined.")
		}
		if u, err := w.resolveURL(a["src"]); err == nil {
			a["src"] = u.String()
		}
		out = append(out, a)
	}
	return out
}

// mediaSessionUpdate reports the Media Session state to the host.
func (w *Window) mediaSessionUpdate() {
	h, ok := w.host.(MediaSessionHost)
	if !ok {
		return
	}
	st := w.mediaSession
	title, artist, album := "", "", ""
	state := ""
	if st != nil {
		if o := st.metadata.Object(); o != nil {
			if md, ok := o.Host().(*mediaMetadata); ok {
				title, artist, album = md.title, md.artist, md.album
			}
		}
		state = st.state
	}
	if state == "none" || state == "" {
		state = "paused"
		if w.media != nil {
			w.media.each(func(m *mediaEl) {
				if !m.paused {
					state = "playing"
				}
			})
		}
	}
	h.MediaSessionChanged(title, artist, album, state)
}

// MediaSessionAction runs a Media Session action handler (media keys);
// it reports false when the page set none (the engine then applies the
// default action to the active media element).
func (w *Window) MediaSessionAction(action string) bool {
	st := w.mediaSession
	if st == nil {
		return false
	}
	h, ok := st.handlers[action]
	if !ok {
		return false
	}
	defer w.guard("MediaSessionAction", w.depth)
	d := w.rt.NewObject()
	_ = d.Set(w.rt, "action", Str(action))
	if _, err := w.rt.Call(h, js.Undefined, d.Value()); err != nil {
		w.reportException(err)
	}
	w.PerformMicrotaskCheckpoint()
	return true
}

var _ = strings.TrimSpace

// rtcContentTypeSupported answers mediaCapabilities for type "webrtc":
// the codec of contentType (a MIME type such as "video/H264", optionally
// with fmtp parameters: profile-level-id, packetization-mode, profile-id)
// must be one RTCRtpSender.getCapabilities (send) or
// RTCRtpReceiver.getCapabilities lists. Nothing is supported while WebRTC
// is off for the document.
func (w *Window) rtcContentTypeSupported(ct string, video, send bool) bool {
	if w.rtcState() == nil || len(ct) > 4096 {
		return false
	}
	mt, params, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	kind := mstream.Audio
	if video {
		kind = mstream.Video
	}
	if !strings.HasPrefix(mt, kind.String()+"/") {
		return false
	}
	switch mt {
	case "video/rtx", "video/red", "video/ulpfec", "video/flexfec-03", "audio/red", "audio/cn", "audio/telephone-event":
		return false // not media codecs
	}
	for _, c := range w.rtcCaps(kind, send).Codecs { // the page's env: per-site hardware video policy
		if strings.EqualFold(c.MimeType, mt) && rtcFmtpMatches(mt, params, c.SDPFmtpLine) {
			return true
		}
	}
	return false
}

// rtcFmtpMatches reports whether the parameters of a "webrtc"
// contentType select the same codec as a capability's sdpFmtpLine
// (libwebrtc's IsSameCodec: H.264 profile and packetization mode, VP9
// and AV1 profile). Parameters the query leaves out match anything: a
// bare "video/H264" asks whether H.264 can be used at all.
func rtcFmtpMatches(mt string, want map[string]string, fmtp string) bool {
	have := map[string]string{}
	for _, kv := range strings.Split(fmtp, ";") {
		if k, v, ok := strings.Cut(strings.TrimSpace(kv), "="); ok {
			have[strings.ToLower(k)] = strings.ToLower(v)
		}
	}
	same := func(k, def string, norm func(string) string) bool {
		w, ok := want[k]
		if !ok {
			return true
		}
		h, ok := have[k]
		if !ok {
			h = def
		}
		return norm(strings.ToLower(w)) == norm(h)
	}
	id := func(s string) string { return s }
	switch mt {
	case "video/h264":
		return same("packetization-mode", "0", id) && same("profile-level-id", "42000a", h264ProfileClass)
	case "video/vp9":
		return same("profile-id", "0", id)
	case "video/av1":
		return same("profile", "0", id)
	}
	return true
}

// h264ProfileClass maps a profile-level-id (6 hex digits) to its profile
// as libwebrtc names them ("" when invalid).
func h264ProfileClass(pli string) string {
	if len(pli) != 6 {
		return ""
	}
	var b [3]byte
	for i := range b {
		var v byte
		for _, ch := range pli[2*i : 2*i+2] {
			switch {
			case ch >= '0' && ch <= '9':
				v = v<<4 | byte(ch-'0')
			case ch >= 'a' && ch <= 'f':
				v = v<<4 | byte(ch-'a'+10)
			default:
				return ""
			}
		}
		b[i] = v
	}
	prof, cons := b[0], b[1]
	switch {
	case (prof == 0x42 || prof == 0x4d || prof == 0x58) && cons&0x40 != 0 && (prof == 0x42 || cons&0x80 != 0):
		return "constrained-baseline"
	case prof == 0x42:
		return "baseline"
	case prof == 0x4d:
		return "main"
	case prof == 0x64 && cons&0x0c == 0x0c:
		return "constrained-high"
	case prof == 0x64:
		return "high"
	case prof == 0xf4:
		return "high-444"
	}
	return ""
}
