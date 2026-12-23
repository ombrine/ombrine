package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"browser/internal/rtctest/check"
	"browser/internal/rtctest/chromium"
	"browser/internal/rtctest/signal"
)

// Peer kinds of the matrix.
const (
	peerA    = "chromium-A"
	peerB    = "chromium-B"
	peerOurs = "ours"
)

// oursPeer is the hook for our engine as a matrix peer: a headless engine
// page on call.html with the fake devices of design d.2. It reports
// "not available" until rtc/pc implements RTCPeerConnection (today a
// stub that fails every call); rows with our engine are listed, not run.
func oursPeer() error { return errors.New("not available: rtc/pc stub") }

type rowSpec struct {
	Offerer  string `json:"offerer"`
	Answerer string `json:"answerer"`
	Codec    string `json:"codec"`
	DC       bool   `json:"dc"`
}

type sideResult struct {
	Peer        string   `json:"peer"`
	ConnectMs   float64  `json:"connectMs"` // page log: remote seen -> connected
	Pair        string   `json:"pair"`      // local/remote candidate types, protocol
	VideoCodec  string   `json:"videoCodec"`
	AudioCodec  string   `json:"audioCodec"`
	Frames      int      `json:"frames"` // remote frames rendered
	MarkerValid int      `json:"markerValid"`
	MarkerLoss  float64  `json:"markerLoss"` // counters never rendered (encoder drops, render cadence, loss)
	Reordered   int      `json:"markerReordered"`
	MaxFreezeMs float64  `json:"maxFreezeMs"`
	PktsLost    float64  `json:"videoPacketsLost"`
	Dropped     float64  `json:"framesDropped"`
	ToneHz      float64  `json:"toneHz"` // page AnalyserNode histogram
	DCRTTms     *float64 `json:"dcRttMs"`
	// Go cross-checks: marker decoded from screenshots of the remote
	// <video> (check.Decode), check.AnalyzeTone of 2.5 s of received PCM.
	PixelOK      int     `json:"pixelOK"`
	PixelTried   int     `json:"pixelTried"`
	GoToneHz     float64 `json:"goToneHz"`
	GoBursts     int     `json:"goBursts"`
	GoBurstGapMs float64 `json:"goBurstPeriodMs"`
	GoGlitches   int     `json:"goGlitches"`
	GoErr        string  `json:"goErr,omitempty"`
}

type rowResult struct {
	rowSpec
	Status        string        `json:"status"` // pass, warn, FAIL, n/a
	Reasons       []string      `json:"reasons,omitempty"`
	ActualOfferer string        `json:"actualOfferer"`
	ReadyAfter    float64       `json:"readyAfterMs"`
	Sides         [2]sideResult `json:"sides"` // offerer, answerer
}

func callMain(args []string) (int, error) {
	fs := flag.NewFlagSet("call", flag.ContinueOnError)
	codecs := fs.String("codecs", "VP8,H264,VP9,AV1", "video codecs (send preference of both pages)")
	offerers := fs.String("offerers", "A,B", "which Chromium makes the offer (A, B)")
	dcMode := fs.String("dc", "both", "data channel: on, off or both")
	dur := fs.Duration("dur", 5*time.Second, "how long a row runs after both peers are ready")
	timeout := fs.Duration("timeout", 45*time.Second, "time limit for both peers to become ready")
	exe := fs.String("chrome", "", "Chromium executable")
	jsonOut := fs.String("json", "", "also write the results as JSON to this file")
	pixels := fs.Bool("pixels", true, "decode the frame marker from screenshots of the remote video (Go check)")
	pcm := fs.Bool("pcm", true, "capture remote audio PCM and analyse it in Go (check.AnalyzeTone)")
	ours := fs.Bool("ours", true, "list the rows with our engine as a peer (reported as not available)")
	if err := fs.Parse(args); err != nil {
		return 2, nil
	}
	var specs []rowSpec
	var dcs []bool
	switch *dcMode {
	case "on":
		dcs = []bool{true}
	case "off":
		dcs = []bool{false}
	case "both":
		dcs = []bool{true, false}
	default:
		return 2, fmt.Errorf("-dc %q: want on, off or both", *dcMode)
	}
	for _, o := range strings.Split(*offerers, ",") {
		off, ans := peerA, peerB
		switch strings.TrimSpace(strings.ToUpper(o)) {
		case "A":
		case "B":
			off, ans = peerB, peerA
		default:
			return 2, fmt.Errorf("-offerers: unknown peer %q", o)
		}
		for _, c := range strings.Split(*codecs, ",") {
			c = strings.ToUpper(strings.TrimSpace(c))
			if c == "" {
				continue
			}
			for _, dc := range dcs {
				specs = append(specs, rowSpec{Offerer: off, Answerer: ans, Codec: c, DC: dc})
			}
		}
	}
	if *ours {
		for _, c := range strings.Split(*codecs, ",") {
			c = strings.ToUpper(strings.TrimSpace(c))
			if c != "" {
				specs = append(specs, rowSpec{Offerer: peerOurs, Answerer: peerA, Codec: c, DC: true},
					rowSpec{Offerer: peerA, Answerer: peerOurs, Codec: c, DC: true})
			}
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 1, err
	}
	srv := &http.Server{Handler: signal.New(signal.Config{}).Handler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln)
	defer srv.Close()
	base := "http://" + ln.Addr().String()

	opts := chromium.Options{Exe: *exe, DisableMDNS: true}
	ba, err := chromium.Launch(opts)
	if err != nil {
		return 1, err
	}
	defer ba.Close()
	bb, err := chromium.Launch(opts)
	if err != nil {
		return 1, err
	}
	defer bb.Close()
	fmt.Printf("Chromium A and B: %s; signal server %s\n", ba.Version(), base)
	browsers := map[string]*chromium.Browser{peerA: ba, peerB: bb}

	var results []rowResult
	fails := 0
	for i, s := range specs {
		var r rowResult
		if s.Offerer == peerOurs || s.Answerer == peerOurs {
			r = rowResult{rowSpec: s, Status: "n/a", Reasons: []string{oursPeer().Error()}}
		} else {
			r = runRow(browsers[s.Offerer], browsers[s.Answerer], base, s, i, *timeout, *dur, *pixels, *pcm)
		}
		if r.Status == "FAIL" {
			fails++
		}
		results = append(results, r)
		fmt.Fprintf(os.Stderr, "row %d/%d %s->%s %s dc=%v: %s %s\n", i+1, len(specs), s.Offerer, s.Answerer, s.Codec, s.DC, r.Status, strings.Join(r.Reasons, "; "))
	}
	printTable(os.Stdout, results)
	if *jsonOut != "" {
		b, err := json.MarshalIndent(map[string]any{"chromium": ba.Version(), "rows": results}, "", "  ")
		if err != nil {
			return 1, err
		}
		if err := os.WriteFile(*jsonOut, append(b, '\n'), 0o644); err != nil {
			return 1, err
		}
	}
	if fails > 0 {
		return 1, nil
	}
	return 0, nil
}

// runRow runs one Chromium-to-Chromium call. The offerer's peer id sorts
// first, so call.html's perfect negotiation makes it the impolite side
// whose offer wins a collision; the answerer's page is opened first.
func runRow(off, ans *chromium.Browser, base string, s rowSpec, idx int, timeout, dur time.Duration, pixels, pcm bool) rowResult {
	r := rowResult{rowSpec: s, Status: "pass"}
	fail := func(format string, args ...any) {
		r.Status = "FAIL"
		r.Reasons = append(r.Reasons, fmt.Sprintf(format, args...))
	}
	// warn: the call works but a quality measurement is out of bounds.
	warn := func(format string, args ...any) {
		if r.Status == "pass" {
			r.Status = "warn"
		}
		r.Reasons = append(r.Reasons, fmt.Sprintf(format, args...))
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout+dur+90*time.Second)
	defer cancel()
	room := fmt.Sprintf("row%d", idx)
	ids := [2]string{fmt.Sprintf("a%d", idx), fmt.Sprintf("b%d", idx)} // offerer, answerer
	dc := 0
	if s.DC {
		dc = 1
	}
	url := func(id string) string {
		return fmt.Sprintf("%s/call.html?room=%s&peer=%s&fake=1&codec=%s&dc=%d", base, room, id, s.Codec, dc)
	}
	pa, err := ans.OpenPeer(ctx, url(ids[1]))
	if err != nil {
		fail("open answerer: %v", err)
		return r
	}
	defer pa.Close()
	if err := pa.WaitFor(ctx, `typeof LOG !== 'undefined' && LOG.some(l => l.indexOf('signaling open') >= 0)`, 20*time.Second); err != nil {
		fail("answerer signaling: %v", err)
		return r
	}
	po, err := off.OpenPeer(ctx, url(ids[0]))
	if err != nil {
		fail("open offerer: %v", err)
		return r
	}
	defer po.Close()
	peers := [2]*chromium.Peer{po, pa}
	start := time.Now()
	for i, p := range peers {
		remote := ids[1-i]
		if err := p.WaitFor(ctx, chromium.ReadyCondition(remote, s.DC, 30, 10), timeout); err != nil {
			fail("%s not ready: %v", []string{"offerer", "answerer"}[i], err)
		}
	}
	r.ReadyAfter = float64(time.Since(start).Milliseconds())
	if r.Status == "FAIL" {
		for i, p := range peers {
			if rep, err := p.Report(ctx); err == nil {
				fillSide(&r.Sides[i], rep, ids[i], ids[1-i])
			}
		}
		return r
	}
	time.Sleep(dur)
	for i, p := range peers {
		side := &r.Sides[i]
		remote := ids[1-i]
		if pixels {
			side.PixelOK, side.PixelTried = pixelCheck(ctx, p, remote)
		}
		if pcm {
			toneCheck(ctx, p, remote, side)
		}
		rep, err := p.Report(ctx)
		if err != nil {
			fail("report: %v", err)
			continue
		}
		fillSide(side, rep, ids[i], remote)
	}
	if v, err := po.Eval(ctx, fmt.Sprintf(`(() => { const c = conns.get(%q); return c && c.pc.currentLocalDescription ? c.pc.currentLocalDescription.type : null; })()`, ids[1])); err == nil {
		var typ string
		json.Unmarshal(v, &typ)
		switch typ {
		case "offer":
			r.ActualOfferer = s.Offerer
		case "answer":
			r.ActualOfferer = s.Answerer
			r.Reasons = append(r.Reasons, "note: the other peer made the last offer")
		}
	}
	// Pass criteria.
	want := "video/" + s.Codec
	for i := range r.Sides {
		sd := &r.Sides[i]
		who := []string{"offerer", "answerer"}[i]
		if !strings.EqualFold(sd.VideoCodec, want) {
			fail("%s received %q, want %s", who, sd.VideoCodec, want)
		}
		if sd.Frames < 30 {
			fail("%s rendered %d frames", who, sd.Frames)
		}
		// The page's marker reader samples one pixel per block, so coding
		// artefacts (seen with AV1) read as wrong counters: apparent
		// reorders and gaps. Marker loss also counts frames the encoder
		// skipped and frames never presented. Those only warn; no valid
		// marker at all, or a long freeze, fails.
		if sd.MarkerValid == 0 {
			fail("%s decoded no frame marker", who)
		} else if sd.MarkerLoss > 0.25 {
			warn("%s marker loss %.1f%%", who, 100*sd.MarkerLoss)
		}
		if sd.Reordered > 0 {
			warn("%s: %d markers out of order (misread?)", who, sd.Reordered)
		}
		if sd.MaxFreezeMs > 1000 {
			fail("%s froze for %.0f ms", who, sd.MaxFreezeMs)
		}
		if math.Abs(sd.ToneHz-440) > 15 {
			fail("%s page tone %v Hz", who, sd.ToneHz)
		}
		if s.DC && sd.DCRTTms == nil {
			fail("%s has no data channel RTT", who)
		}
		if pixels && sd.PixelTried > 0 && sd.PixelOK == 0 {
			fail("%s: no marker decoded from screenshots", who)
		}
		if pcm && sd.GoErr == "" && math.Abs(sd.GoToneHz-440) > 5 {
			fail("%s Go tone %.1f Hz", who, sd.GoToneHz)
		}
	}
	return r
}

func fillSide(sd *sideResult, rep chromium.Report, self, remote string) {
	sd.Peer = self
	c, ok := rep.Conns[remote]
	if !ok {
		return
	}
	if d, ok := rep.ConnectTime(remote); ok {
		sd.ConnectMs = float64(d.Microseconds()) / 1000
	}
	if p := c.SelectedPair; p != nil {
		sd.Pair = p.Local + "/" + p.Remote + " " + p.Protocol
	}
	sd.VideoCodec = c.InboundCodec("video")
	sd.AudioCodec = c.InboundCodec("audio")
	iv := c.Inbound("video")
	sd.Dropped = iv.FramesDropped
	sd.PktsLost = iv.PacketsLost
	if v := c.Video; v != nil {
		sd.Frames = v.Frames
		sd.MarkerValid = v.Marker.Valid
		sd.MarkerLoss = v.Marker.Loss()
		sd.Reordered = v.Marker.Reordered
		sd.MaxFreezeMs = v.MaxFreezeMs
	}
	if a := c.Audio; a != nil {
		sd.ToneHz = a.DominantHz
	}
	if d := c.DC; d != nil {
		sd.DCRTTms = d.RTTAvgMs
	}
}

// pixelCheck screenshots the remote <video> of call.html six times and
// decodes the frame marker with check.Decode.
func pixelCheck(ctx context.Context, p *chromium.Peer, remote string) (ok, tried int) {
	raw, err := p.Eval(ctx, fmt.Sprintf(`(() => { const v = document.querySelector('#r-%s video'); if (!v) return null;
  const r = v.getBoundingClientRect(); return {x: r.x, y: r.y, w: r.width, h: r.height}; })()`, remote))
	if err != nil {
		return 0, 0
	}
	var rect *struct{ X, Y, W, H float64 }
	if json.Unmarshal(raw, &rect) != nil || rect == nil || rect.W < 40 || rect.H < 4 {
		return 0, 0
	}
	for i := 0; i < 6; i++ {
		img, err := p.Screenshot(ctx, rect.X, rect.Y, rect.W, rect.H)
		tried++
		if err != nil {
			continue
		}
		if _, good := check.Decode(img); good {
			ok++
		}
		time.Sleep(150 * time.Millisecond)
	}
	return ok, tried
}

// pcmJS records 2.5 s of the remote audio track as received (after the
// jitter buffer and decoder) with MediaStreamTrackProcessor, which this
// Chromium-only tool may use; samples are sent as int16 to keep the
// result small.
const pcmJS = `(async () => {
  const c = conns.get(%q); const a = c && c.entry.audio;
  if (!a) return {error: 'no remote audio'};
  if (typeof MediaStreamTrackProcessor !== 'function') return {error: 'no MediaStreamTrackProcessor'};
  const track = a.src.mediaStream.getAudioTracks()[0];
  if (!track) return {error: 'no audio track'};
  const reader = new MediaStreamTrackProcessor({track}).readable.getReader();
  const pcm = []; let rate = 0; const end = Date.now() + 5000;
  try {
    while (Date.now() < end && (!rate || pcm.length < 2.5 * rate)) {
      const {value, done} = await reader.read();
      if (done) break;
      rate = value.sampleRate;
      const n = value.numberOfFrames, buf = new Float32Array(n);
      value.copyTo(buf, {planeIndex: 0, format: 'f32-planar'});
      value.close();
      for (let i = 0; i < n; i++) pcm.push(Math.round(Math.max(-1, Math.min(1, buf[i])) * 32767));
    }
  } finally { reader.cancel().catch(() => {}); }
  return {rate, pcm};
})()`

func toneCheck(ctx context.Context, p *chromium.Peer, remote string, sd *sideResult) {
	raw, err := p.EvalJSON(ctx, fmt.Sprintf(pcmJS, remote))
	if err != nil {
		sd.GoErr = err.Error()
		return
	}
	var res struct {
		Error string  `json:"error"`
		Rate  int     `json:"rate"`
		PCM   []int32 `json:"pcm"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		sd.GoErr = err.Error()
		return
	}
	if res.Error != "" || len(res.PCM) == 0 {
		sd.GoErr = "pcm capture: " + res.Error
		return
	}
	pcm := make([]float32, len(res.PCM))
	for i, v := range res.PCM {
		pcm[i] = float32(v) / 32767
	}
	rep, err := check.AnalyzeTone(pcm, res.Rate, check.ToneOptions{})
	if err != nil {
		sd.GoErr = err.Error()
		return
	}
	sd.GoToneHz = math.Round(rep.DominantHz*10) / 10
	sd.GoBursts = len(rep.BurstOnsets)
	sd.GoBurstGapMs = math.Round(rep.BurstPeriod * 1000)
	sd.GoGlitches = rep.Glitches
	if rep.Silent {
		sd.GoErr = "silent"
	}
}

func printTable(f *os.File, rows []rowResult) {
	w := tabwriter.NewWriter(f, 0, 0, 1, ' ', 0)
	fmt.Fprintln(w, "offerer\tanswerer\tcodec\tdc\tstatus\tconnect ms\tframes\tmarker loss\tmax freeze ms\tpx marker\ttone Hz page\ttone Go (Hz/bursts/period/glitches)\tdc rtt ms\tpair\tnotes")
	for _, r := range rows {
		dc := "off"
		if r.DC {
			dc = "on"
		}
		if r.Status == "n/a" {
			fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t\t\t\t\t\t\t\t\t\t%s\n", r.Offerer, r.Answerer, r.Codec, dc, r.Status, strings.Join(r.Reasons, "; "))
			continue
		}
		o, a := r.Sides[0], r.Sides[1]
		rtt := func(s sideResult) string {
			if s.DCRTTms == nil {
				return "-"
			}
			return fmt.Sprintf("%.2f", *s.DCRTTms)
		}
		goTone := func(s sideResult) string {
			if s.GoErr != "" {
				return "err"
			}
			return fmt.Sprintf("%.1f/%d/%.0f/%d", s.GoToneHz, s.GoBursts, s.GoBurstGapMs, s.GoGlitches)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%.0f|%.0f\t%d|%d\t%.1f%%|%.1f%%\t%.0f|%.0f\t%d/%d|%d/%d\t%.0f|%.0f\t%s|%s\t%s|%s\t%s\t%s\n",
			r.Offerer, r.Answerer, r.Codec, dc, r.Status,
			o.ConnectMs, a.ConnectMs, o.Frames, a.Frames, 100*o.MarkerLoss, 100*a.MarkerLoss, o.MaxFreezeMs, a.MaxFreezeMs,
			o.PixelOK, o.PixelTried, a.PixelOK, a.PixelTried, o.ToneHz, a.ToneHz,
			goTone(o), goTone(a), rtt(o), rtt(a), o.Pair, strings.Join(r.Reasons, "; "))
	}
	w.Flush()
	fmt.Fprintln(f, "values: offerer|answerer as received by that side")
}
