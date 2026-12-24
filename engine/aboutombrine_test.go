package engine

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/dom"
	htmlp "browser/html"
	"browser/internal/i18n"
	"browser/media/codec/audio/pcm"
	"browser/media/container/wav"
	"browser/media/pipeline"
	"browser/platform"
	"browser/platform/headless"
	"browser/profile"
	"browser/textgrid"
	"browser/webapi"
)

// TestAboutOmbrineGUI verifies that about:ombrine renders in GUI mode
// with the logo fish animation, reduced-motion CSS, no scripts, an
// <audio controls preload="none"> element without autoplay, and
// working script-free audio playback on user click/command.
func TestAboutOmbrineGUI(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	i18n.SetLanguage(i18n.English)

	tp := newTestPage(t, false)
	tp.load("about:ombrine")

	var serialized, cssText, audioSrc, preload string
	var hasControls, hasAutoplay, hasScript, hasSVG, scripting, opaque, isNullWin bool
	tp.do(func(d *Doc) {
		doc := d.Document()
		serialized = htmlp.Serialize(&doc.Node)
		scripting = d.ds.scripting
		opaque = d.ds.opaque
		_, isNullWin = d.ds.win.(nullWindow)

		if len(doc.GetElementsByTagName("script")) > 0 {
			hasScript = true
		}
		for _, st := range doc.GetElementsByTagName("style") {
			cssText += st.TextContent()
		}
		if svgs := doc.GetElementsByTagName("svg"); len(svgs) > 0 {
			hasSVG = true
		}
		if a := doc.GetElementByID("croak"); a != nil {
			audioSrc = a.GetAttr("src")
			preload = a.GetAttr("preload")
			hasControls = a.HasAttribute("controls")
			hasAutoplay = a.HasAttribute("autoplay")
		}
	})

	if hasScript {
		t.Fatal("about:ombrine contains a <script> element")
	}
	if scripting || !opaque || !isNullWin {
		t.Fatalf("internal page invariants violated: scripting=%v opaque=%v nullWin=%v", scripting, opaque, isNullWin)
	}
	if !hasSVG {
		t.Fatal("about:ombrine missing inline SVG logo fish")
	}
	for _, want := range []string{
		"Ombrine (Argyrosomus regius). Up to 2 m long. Drums to find its friends. This browser is smaller, quieter, and sends no drumming to anyone.",
		"#102B40",
		"#85E6D0",
		"#FFB577",
		"prefers-reduced-motion: reduce",
		"@keyframes ombrine-swim",
	} {
		if !strings.Contains(serialized, want) {
			t.Errorf("about:ombrine DOM lacks %q", want)
		}
	}
	if !strings.Contains(cssText, "prefers-reduced-motion: reduce") || !strings.Contains(cssText, "animation:none") {
		t.Errorf("about:ombrine CSS lacks reduced-motion rule")
	}
	if !hasControls || hasAutoplay || preload != "none" {
		t.Fatalf("<audio> attributes wrong: controls=%v autoplay=%v preload=%q", hasControls, hasAutoplay, preload)
	}
	if !strings.HasPrefix(audioSrc, "data:audio/wav;base64,") {
		t.Fatalf("<audio> src = %q, want data:audio/wav;base64,...", audioSrc)
	}
	if strings.Contains(serialized, "http://") || strings.Contains(serialized, "https://") {
		t.Errorf("about:ombrine references a network URL")
	}

	// Verify animation runs normally and stops under prefers-reduced-motion.
	var animNormal, animReduced string
	tp.do(func(d *Doc) {
		fish, _ := d.Document().QuerySelector(".fish-swim")
		if fish != nil {
			if cs := d.ds.res.Style(fish); cs != nil && len(cs.AnimationName) > 0 {
				animNormal = cs.AnimationName[0]
			}
		}
	})
	if animNormal != "ombrine-swim" {
		t.Errorf("normal animation-name = %q, want ombrine-swim", animNormal)
	}
	tp.SetMediaPrefs(MediaPrefs{ReducedMotion: true})
	tp.waitFor("reduced motion style", func(d *Doc) bool {
		fish, _ := d.Document().QuerySelector(".fish-swim")
		if fish == nil {
			return false
		}
		cs := d.ds.res.Style(fish)
		return cs != nil && (len(cs.AnimationName) == 0 || cs.AnimationName[0] == "none")
	})
	tp.do(func(d *Doc) {
		fish, _ := d.Document().QuerySelector(".fish-swim")
		if fish != nil {
			if cs := d.ds.res.Style(fish); cs != nil && len(cs.AnimationName) > 0 {
				animReduced = cs.AnimationName[0]
			}
		}
	})
	if animReduced != "" && animReduced != "none" {
		t.Errorf("reduced-motion animation-name = %q, want none", animReduced)
	}

	// Screenshot renders cleanly without error.
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	shot, err := tp.Screenshot(ctx)
	if err != nil {
		t.Fatalf("Screenshot: %v", err)
	}
	if shot == nil || shot.Bounds().Empty() {
		t.Fatal("empty screenshot")
	}

	// Verify <audio controls preload="none"> starts paused (no autoplay),
	// and plays to completion when triggered by a user command.
	tp.do(func(d *Doc) {
		a := d.Document().GetElementByID("croak")
		mw := d.ds.mediaWin()
		if mw == nil {
			t.Fatal("mediaWin is nil on about:ombrine")
		}
		st, ok := mw.MediaElementState(a)
		if !ok || !st.Paused || st.Error {
			t.Fatalf("initial audio state: ok=%v %+v", ok, st)
		}
		mw.MediaCommand(a, "toggle", 0)
	})
	deadline := time.Now().Add(testTimeout)
	for {
		var st webapi.MediaState
		var ok bool
		tp.do(func(d *Doc) {
			a := d.Document().GetElementByID("croak")
			mw := d.ds.mediaWin()
			if mw != nil {
				st, ok = mw.MediaElementState(a)
			}
		})
		if ok && st.Error {
			t.Fatalf("croak audio error: %+v", st)
		}
		if ok && st.Ended && st.Paused && st.Duration >= 0.8 && st.Duration <= 1.5 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for croak audio ended; ok=%v state=%+v", ok, st)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// realLikeAudioStream simulates a real audio output (like PulseAudio /
// PipeWire on an ALSA or Bluetooth sink) that consumes audio in real
// time in whole periods and subtracts sinkLat from Position, stalling
// its reported position when the stream buffer runs dry.
type realLikeAudioStream struct {
	cfg           platform.AudioConfig
	periodFrames  int64
	sinkLatFrames int64
	capFrames     int64

	mu       sync.Mutex
	wake     chan struct{}
	written  int64
	consumed int64
	base     int64
	last     time.Time
	paused   bool
	closed   bool
	done     chan struct{}
}

func newRealLikeAudioStream(cfg platform.AudioConfig, period, sinkLat time.Duration) *realLikeAudioStream {
	capFr := max(int64(100*time.Millisecond*time.Duration(cfg.SampleRate)/time.Second), 1)
	perFr := max(int64(period*time.Duration(cfg.SampleRate)/time.Second), 1)
	latFr := max(int64(sinkLat*time.Duration(cfg.SampleRate)/time.Second), 0)
	return &realLikeAudioStream{
		cfg:           cfg,
		periodFrames:  perFr,
		sinkLatFrames: latFr,
		capFrames:     capFr,
		wake:          make(chan struct{}),
		last:          time.Now(),
		done:          make(chan struct{}),
	}
}

func (s *realLikeAudioStream) signalLocked() {
	close(s.wake)
	s.wake = make(chan struct{})
}

func (s *realLikeAudioStream) advanceLocked(now time.Time) {
	if s.paused || s.closed {
		s.last = now
		return
	}
	avail := s.written - s.consumed
	if avail < s.periodFrames {
		s.last = now
		return
	}
	dt := now.Sub(s.last)
	due := int64(dt.Seconds() * float64(s.cfg.SampleRate))
	periods := min(due, avail) / s.periodFrames
	if periods > 0 {
		step := periods * s.periodFrames
		s.consumed += step
		s.last = s.last.Add(time.Duration(float64(step) / float64(s.cfg.SampleRate) * float64(time.Second)))
		s.signalLocked()
	}
}

func (s *realLikeAudioStream) Write(p []float32) (int, error) {
	ch := s.cfg.Channels
	if len(p)%ch != 0 {
		return 0, platform.ErrAudioFormat
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	done := 0
	for done < len(p) {
		if s.closed {
			return done, platform.ErrAudioClosed
		}
		s.advanceLocked(time.Now())
		space := s.capFrames - (s.written - s.consumed)
		if space <= 0 {
			w := s.wake
			s.mu.Unlock()
			t := time.NewTimer(5 * time.Millisecond)
			select {
			case <-t.C:
			case <-w:
			}
			t.Stop()
			s.mu.Lock()
			continue
		}
		n := min(int64((len(p)-done)/ch), space)
		if s.written-s.consumed < s.periodFrames {
			s.last = time.Now()
		}
		s.written += n
		done += int(n) * ch
	}
	return done, nil
}

func (s *realLikeAudioStream) Writable() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0
	}
	s.advanceLocked(time.Now())
	return int(max(s.capFrames-(s.written-s.consumed), 0))
}

func (s *realLikeAudioStream) Position() (int64, time.Time) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advanceLocked(now)
	audible := s.consumed - s.sinkLatFrames
	if audible < 0 {
		audible = 0
	}
	// Zero time when underrun so callers do not extrapolate a stalled sink.
	if s.written-s.consumed < s.periodFrames || s.paused || s.closed {
		return s.base + audible, time.Time{}
	}
	return s.base + audible, now
}

func (s *realLikeAudioStream) Latency() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.advanceLocked(time.Now())
	return time.Duration(float64(s.written-s.consumed+s.sinkLatFrames) / float64(s.cfg.SampleRate) * float64(time.Second))
}

func (s *realLikeAudioStream) Pause() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return platform.ErrAudioClosed
	}
	s.advanceLocked(time.Now())
	s.paused = true
	s.signalLocked()
	return nil
}

func (s *realLikeAudioStream) Resume() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return platform.ErrAudioClosed
	}
	s.paused = false
	s.last = time.Now()
	s.signalLocked()
	return nil
}

func (s *realLikeAudioStream) Flush() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return platform.ErrAudioClosed
	}
	s.advanceLocked(time.Now())
	audible := s.consumed - s.sinkLatFrames
	if audible < 0 {
		audible = 0
	}
	s.base += audible
	s.written = 0
	s.consumed = 0
	s.signalLocked()
	return nil
}

func (s *realLikeAudioStream) Drain() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for !s.closed {
		s.advanceLocked(time.Now())
		if s.consumed >= s.written {
			s.base += s.written
			s.written = 0
			s.consumed = 0
			return nil
		}
		w := s.wake
		s.mu.Unlock()
		t := time.NewTimer(5 * time.Millisecond)
		select {
		case <-t.C:
		case <-w:
		}
		t.Stop()
		s.mu.Lock()
	}
	return platform.ErrAudioClosed
}

func (s *realLikeAudioStream) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		close(s.done)
		s.signalLocked()
	}
	return nil
}

func (s *realLikeAudioStream) Done() <-chan struct{}        { return s.done }
func (s *realLikeAudioStream) Err() error                   { return nil }
func (s *realLikeAudioStream) Config() platform.AudioConfig { return s.cfg }

// TestAboutOmbrineAudioOutputs verifies that about:ombrine's croak
// audio plays to completion both on the silent fallback and on a
// real-like output with whole-period consumption and high sink latency
// (~297 ms, which previously stalled at ~0.903 s and timed out).
func TestAboutOmbrineAudioOutputs(t *testing.T) {
	modes := []struct {
		name string
		open func(platform.AudioConfig) (platform.AudioStream, error, error)
	}{
		{
			name: "silent_fallback",
			open: func(c platform.AudioConfig) (platform.AudioStream, error, error) {
				s, err := headless.NewAudioStream(c)
				return s, platform.ErrNoAudio, err
			},
		},
		{
			name: "real_like_sink_latency_and_periods",
			open: func(c platform.AudioConfig) (platform.AudioStream, error, error) {
				return newRealLikeAudioStream(c, 25*time.Millisecond, 297*time.Millisecond), nil, nil
			},
		},
	}
	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			old := openNormalAudio
			openNormalAudio = m.open
			t.Cleanup(func() { openNormalAudio = old })

			tp := newTestPage(t, false)
			tp.load("about:ombrine")
			tp.do(func(d *Doc) {
				a := d.Document().GetElementByID("croak")
				d.ds.mediaWin().MediaCommand(a, "toggle", 0)
			})
			deadline := time.Now().Add(5 * time.Second)
			for {
				var st webapi.MediaState
				var ok bool
				tp.do(func(d *Doc) {
					a := d.Document().GetElementByID("croak")
					st, ok = d.ds.mediaWin().MediaElementState(a)
				})
				if ok && st.Error {
					t.Fatalf("croak audio error: %+v", st)
				}
				if ok && st.Ended && st.Paused && st.Duration >= 0.8 && st.Duration <= 1.5 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("timeout waiting for croak ended (%s); state=%+v", m.name, st)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}

	// Verify regular scripted web pages (<audio> / new Audio()) also
	// fire 'ended' on a real-like output with high sink latency and
	// whole-period consumption.
	t.Run("web_page_audio_ended_real_like_output", func(t *testing.T) {
		old := openNormalAudio
		openNormalAudio = func(c platform.AudioConfig) (platform.AudioStream, error, error) {
			return newRealLikeAudioStream(c, 25*time.Millisecond, 297*time.Millisecond), nil, nil
		}
		t.Cleanup(func() { openNormalAudio = old })

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/croak.wav":
				w.Header().Set("Content-Type", "audio/wav")
				w.Write(ombrineCroakWAV)
			default:
				w.Header().Set("Content-Type", "text/html")
				w.Write([]byte(`<!doctype html><body><script>
const a = new Audio('/croak.wav');
a.addEventListener('ended', () => {
  document.body.dataset.ended = a.ended + ':' + a.paused + ':' + a.currentTime.toFixed(2);
});
a.addEventListener('error', () => {
  document.body.dataset.err = String(a.error && a.error.code);
});
window._a = a;
</script></body>`))
			}
		}))
		defer srv.Close()

		tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
		tp.load(srv.URL + "/")
		// Activate page with a click so play() is allowed.
		tp.SendInput(platform.MouseEvent{X: 10, Y: 10, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: 1})
		tp.SendInput(platform.MouseEvent{X: 10, Y: 10, Kind: platform.MouseUp, Button: platform.ButtonLeft})
		tp.waitFor("activation", func(d *Doc) bool { return d.ds.stickyActivation })
		tp.Eval("window._a.play()")
		deadline := time.Now().Add(5 * time.Second)
		for {
			var endedVal, errVal string
			tp.do(func(d *Doc) {
				b := d.Document().Body()
				endedVal, _ = b.GetAttribute("data-ended")
				errVal, _ = b.GetAttribute("data-err")
			})
			if errVal != "" {
				t.Fatalf("audio error code %s", errVal)
			}
			if endedVal != "" {
				if endedVal != "true:true:1.00" {
					t.Errorf("ended state = %q, want true:true:1.00", endedVal)
				}
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("timeout waiting for new Audio() ended on real-like output")
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
}

// TestAboutOmbrineTextMode verifies text-mode rendering shows the
// static ASCII fish and the card, with no scripts and no autoplay.
func TestAboutOmbrineTextMode(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	i18n.SetLanguage(i18n.English)

	tp := newTestPage(t, false, func(c *Config) {
		c.Width = int(80 * textgrid.CellW)
		c.Height = 600
		c.Fonts = TextFonts()
		c.TextMode = true
	})
	tp.load("about:ombrine")

	var out string
	var hasScript, hasAutoplay bool
	tp.do(func(d *Doc) {
		doc := d.Document()
		hasScript = len(doc.GetElementsByTagName("script")) > 0
		if a := doc.GetElementByID("croak"); a != nil {
			hasAutoplay = a.HasAttribute("autoplay")
		}
		if g := d.TextGrid(); g != nil {
			out = g.Dump(textgrid.DumpOptions{})
		}
	})
	if hasScript {
		t.Fatal("text mode about:ombrine has <script>")
	}
	if hasAutoplay {
		t.Fatal("text mode about:ombrine <audio> has autoplay")
	}
	if !strings.Contains(out, "><(((º>") {
		t.Errorf("text-mode output lacks ASCII fish:\n%s", out)
	}
	flat := strings.Join(strings.Fields(strings.ReplaceAll(out, "│", " ")), " ")
	for _, want := range []string{
		"Ombrine (Argyrosomus regius). Up to 2 m long.",
		"Drums to find its friends.",
		"This browser is smaller, quieter, and sends no drumming to anyone.",
	} {
		if !strings.Contains(flat, want) {
			t.Errorf("text-mode output lacks %q:\n%s", want, out)
		}
	}
}

// TestAboutOmbrineI18n checks the English, French and Spanish strings.
func TestAboutOmbrineI18n(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })

	cases := []struct {
		lang      i18n.Lang
		wantCard  string
		wantCroak string
	}{
		{
			lang:      i18n.English,
			wantCard:  "Ombrine (Argyrosomus regius). Up to 2 m long. Drums to find its friends. This browser is smaller, quieter, and sends no drumming to anyone.",
			wantCroak: "Croak",
		},
		{
			lang:      i18n.French,
			wantCard:  "Ombrine (Argyrosomus regius). Jusqu’à 2 m de long. Tambourine pour retrouver ses amis. Ce navigateur est plus petit, plus silencieux et n’envoie aucun tambourinement à personne.",
			wantCroak: "Tambourinement",
		},
		{
			lang:      i18n.Spanish,
			wantCard:  "Ombrine (Argyrosomus regius). Hasta 2 m de largo. Tamborilea para encontrar a sus amigos. Este navegador es más pequeño, más silencioso y no envía ningún tamborileo a nadie.",
			wantCroak: "Tamborileo",
		},
	}
	for _, tc := range cases {
		i18n.SetLanguage(tc.lang)
		tp := newTestPage(t, false)
		tp.load("about:ombrine")
		txt := docText(tp)
		if !strings.Contains(txt, tc.wantCard) {
			t.Errorf("%s: card text missing %q:\n%s", tc.lang, tc.wantCard, txt)
		}
		if !strings.Contains(txt, tc.wantCroak) {
			t.Errorf("%s: croak label missing %q:\n%s", tc.lang, tc.wantCroak, txt)
		}
		var docLang string
		tp.do(func(d *Doc) {
			if r := d.Document().DocumentElement(); r != nil {
				docLang = r.GetAttr("lang")
			}
		})
		if docLang != tc.lang.Tag() {
			t.Errorf("%s: <html lang=%q>, want %q", tc.lang, docLang, tc.lang.Tag())
		}
	}
}

// TestAboutOmbrinePolicyAndPrivate verifies internal-page access rules
// and private window support.
func TestAboutOmbrinePolicyAndPrivate(t *testing.T) {
	target := mustURL(t, "about:ombrine")
	if !isInternalPage(target) {
		t.Fatal("about:ombrine is not treated as an internal page")
	}
	for _, from := range []string{"about:version", "about:help", "about:settings"} {
		if err := navigationAllowed(mustURL(t, from), target, true); err != nil {
			t.Errorf("%s -> about:ombrine (top-level): %v", from, err)
		}
		if err := navigationAllowed(mustURL(t, from), target, false); err == nil {
			t.Errorf("%s -> about:ombrine (iframe) was allowed", from)
		}
	}
	for _, from := range []string{"https://example.com/", "http://localhost/", "file:///tmp/x.html"} {
		if err := navigationAllowed(mustURL(t, from), target, true); err == nil {
			t.Errorf("%s -> about:ombrine was allowed", from)
		}
		if err := subresourceAllowed(mustURL(t, from), target); err == nil {
			t.Errorf("%s subresource about:ombrine was allowed", from)
		}
	}

	// Private profile works cleanly.
	priv := profile.OpenPrivate(profile.DefaultPrefs(), nil)
	tp := newTestPage(t, false, withProfile(priv))
	tp.load("about:ombrine")
	if txt := docText(tp); !strings.Contains(txt, "Argyrosomus regius") {
		t.Errorf("private window about:ombrine failed to render:\n%s", txt)
	}
	var h1s int
	tp.do(func(d *Doc) {
		h1s = len(d.Document().GetElementsByTagName("h1"))
		var cur int
		d.Document().Walk(func(n *dom.Node) bool {
			if n.Type == dom.ElementNode && n.LocalName == "a" && n.GetAttr("aria-current") == "page" {
				cur++
			}
			return true
		})
		if cur != 0 {
			t.Errorf("about:ombrine unexpectedly marked %d nav items aria-current", cur)
		}
	})
	if h1s != 1 {
		t.Errorf("about:ombrine h1 count = %d, want 1", h1s)
	}
}

// TestAboutOmbrineCroakWAV checks that the embedded WAV file is small
// (< 40 KB), valid PCM WAV decodable by the engine's own wav + pcm
// packages, about 1 s long, and non-silent without clipping.
func TestAboutOmbrineCroakWAV(t *testing.T) {
	if len(ombrineCroakWAV) == 0 || len(ombrineCroakWAV) >= 40<<10 {
		t.Fatalf("aboutombrine_croak.wav size = %d bytes, want (0, %d)", len(ombrineCroakWAV), 40<<10)
	}
	if !wav.Sniff(ombrineCroakWAV) {
		t.Fatal("aboutombrine_croak.wav does not sniff as WAV")
	}
	dm, err := wav.Open(pipeline.NewCompleteSource(ombrineCroakWAV))
	if err != nil {
		t.Fatalf("wav.Open: %v", err)
	}
	dur := dm.Duration().Seconds()
	if dur < 0.8 || dur > 1.5 {
		t.Fatalf("WAV duration = %.3fs, want ~1s", dur)
	}
	tracks := dm.Tracks()
	if len(tracks) != 1 {
		t.Fatalf("WAV tracks = %d, want 1", len(tracks))
	}
	dec := pcm.NewDecoder()
	if err := dec.Configure(tracks[0].Config, tracks[0].SampleRate, tracks[0].Channels); err != nil {
		t.Fatalf("pcm.Configure: %v", err)
	}
	defer dec.Close()

	var peak float64
	var totalFrames int
	for {
		smp, err := dm.ReadSample()
		if err != nil {
			break
		}
		buf, err := dec.Decode(smp)
		if err != nil {
			t.Fatalf("pcm.Decode: %v", err)
		}
		if buf != nil {
			totalFrames += buf.Frames()
			for _, v := range buf.Data {
				if a := math.Abs(float64(v)); a > peak {
					peak = a
				}
			}
		}
	}
	if totalFrames == 0 {
		t.Fatal("decoded 0 frames from aboutombrine_croak.wav")
	}
	if peak < 0.2 || peak > 0.99 {
		t.Fatalf("WAV peak amplitude = %.3f, want in [0.2, 0.99]", peak)
	}
}

// TestInternalMediaBoundsAndSafety checks that internalMedia refuses
// non-data URLs, ignores NaN volume, and never loads until play.
func TestInternalMediaBoundsAndSafety(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load("about:ombrine")

	tp.do(func(d *Doc) {
		a := d.Document().GetElementByID("croak")
		mw := d.ds.mediaWin()
		if mw == nil {
			t.Fatal("mediaWin is nil")
		}
		// NaN/Inf volume must be ignored, preserving valid volume.
		mw.MediaCommand(a, "volume", 0.5)
		mw.MediaCommand(a, "volume", math.NaN())
		mw.MediaCommand(a, "volume", math.Inf(1))
		st, ok := mw.MediaElementState(a)
		if !ok || st.Volume != 0.5 {
			t.Fatalf("volume after NaN/Inf = %v (ok=%v), want 0.5", st.Volume, ok)
		}

		// Non-data URLs (network/file) are rejected on play.
		for _, badURL := range []string{"https://example.com/a.wav", "file:///etc/passwd", "about:blank"} {
			el := d.Document().CreateElement("audio")
			el.SetAttribute("src", badURL)
			d.Document().Body().AppendChild(el)
			mw.MediaCommand(el, "play", 0)
			st, ok := mw.MediaElementState(el)
			if !ok || !st.Error || !st.Paused {
				t.Errorf("bad URL %q: state ok=%v err=%v paused=%v, want error+paused", badURL, ok, st.Error, st.Paused)
			}
		}
	})
}
