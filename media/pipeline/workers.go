package pipeline

import (
	"errors"
	"math"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
)

// maxDecodeErrors is how many consecutive undecodable samples end
// playback with MEDIA_ERR_DECODE (one corrupt frame does not).
const maxDecodeErrors = 8

// wait blocks until the state changes; the caller holds p.mu.
func (p *Player) waitLocked() { p.cond.Wait() }

// dataWake is the readers' wake function: new data may be available.
func (p *Player) dataWake() {
	p.mu.Lock()
	p.dataSeq++
	p.cond.Broadcast()
	p.mu.Unlock()
}

func (p *Player) guardWorker(kind string) {
	if r := recover(); r != nil {
		p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: internal error in "+kind+" worker")
	}
}

// videoWorker pulls samples, decodes them and queues frames ahead of
// the clock (at most Config.VideoQueue).
func (p *Player) videoWorker(v *vtrack, _ uint64) {
	defer p.wg.Done()
	defer p.guardWorker("video")
	errs := 0
	var lastPTS time.Duration
	for {
		p.mu.Lock()
		for !p.closed && p.err == nil {
			qMax := p.cfg.VideoQueue
			if v.curLayer != 0 && qMax > 5 {
				qMax = 5
			}
			needSwitch := v.dec != nil && v.wantLayer != v.curLayer
			if !p.suspend && (v.seekGen != p.seekGen || needSwitch || (len(v.queue) < qMax && !v.eos)) {
				break
			}
			p.waitLocked()
		}
		if p.closed || p.err != nil {
			p.mu.Unlock()
			return
		}
		gen, target, seq := p.seekGen, p.target, p.dataSeq
		reseek := v.seekGen != gen
		if !reseek && v.prerollTarget > target {
			target = v.prerollTarget
		}
		wantLayer := v.wantLayer
		switchLayer := !reseek && v.dec != nil && wantLayer != v.curLayer
		var curPos time.Duration
		if switchLayer {
			// (only here: the clock may query the audio output)
			curPos = p.clockLocked(p.cfg.Now())
		}
		p.mu.Unlock()
		if switchLayer {
			switched := false
			if sl, ok := v.dec.(video.SurfaceLayerSetter); ok && sl.SetSurfaceLayer(wantLayer) {
				switched = true
			}
			p.mu.Lock()
			// A failed switch away from a Surface resets the decoder to
			// CPU frames (it needs a key frame): restart from one too.
			restart := switched || v.curLayer != 0
			if !switched {
				// Decoder cannot target a Surface (e.g. Go fallback): stay in software mode.
				v.wantLayer = 0
				wantLayer = 0
			}
			if restart {
				for _, f := range v.queue {
					releaseV(f)
				}
				v.queue = nil
				v.eos = false
				v.ready = false
				v.showNext = true
				v.prerollTarget = curPos
			}
			v.curLayer = wantLayer
			if wantLayer != 0 {
				p.ensureSurfacePacerLocked()
			} else {
				v.surfaceActive = false
			}
			p.cond.Broadcast()
			p.wakePacer() // (exits once no layer is wanted)
			p.mu.Unlock()
			if restart {
				v.r.Seek(curPos)
			}
			continue
		}
		if reseek {
			if v.dec != nil {
				for _, f := range v.dec.Flush() {
					f.Release()
				}
			}
			v.r.Seek(target)
			p.mu.Lock()
			for _, f := range v.queue {
				releaseV(f)
			}
			v.queue = nil
			v.eos, v.ready, v.starved = false, false, false
			v.seekGen = gen
			v.prerollTarget = target
			p.mu.Unlock()
			continue
		}
		s, cfg, st := v.r.Next()
		switch st {
		case media.ReadWait:
			p.mu.Lock()
			// (notified below, after the wait: a defer here would pile
			// up one call per starvation for the worker's lifetime)
			v.starved = true
			for !p.closed && p.dataSeq == seq && p.seekGen == gen && !p.suspend && p.err == nil {
				p.waitLocked()
			}
			p.mu.Unlock()
			p.notify()
			continue
		case media.ReadEOF:
			var tail []*video.Frame
			if v.dec != nil {
				tail = v.dec.Flush()
			}
			p.mu.Lock()
			if p.seekGen == gen {
				p.pushFramesLocked(v, tail, target)
				v.eos = true
				v.ready = true
			} else {
				for _, f := range tail {
					f.Release()
				}
			}
			p.cond.Broadcast()
			p.mu.Unlock()
			p.notify()
			continue
		case media.ReadError:
			p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: demuxer error")
			return
		}
		v.starved = false
		if cfg == nil {
			cfg = v.cfg
		}
		if v.dec == nil || cfg != v.cfg {
			if v.dec == nil || cfg.Codec != v.cfg.Codec || string(cfg.Config) != string(v.cfg.Config) || cfg.Width != v.cfg.Width || cfg.Height != v.cfg.Height {
				if v.dec == nil || cfg.Codec != v.cfg.Codec {
					if v.dec != nil {
						v.dec.Close()
					}
					v.dec = video.NewWithOptions(cfg.Codec, video.Options{Threads: p.cfg.DecoderThreads, MaxPixels: p.cfg.MaxPixels,
						NoPlatform: p.cfg.NoPlatformVideo, SurfaceLayer: wantLayer})
					if v.dec == nil {
						p.fail(ErrSrcUnsupported, "DECODER_ERROR_NOT_SUPPORTED: no decoder for "+cfg.Codec)
						return
					}
					p.mu.Lock()
					if wantLayer != 0 {
						if _, ok := v.dec.(video.SurfaceLayerSetter); ok {
							v.curLayer = wantLayer
							p.ensureSurfacePacerLocked()
						} else {
							v.curLayer = 0
						}
					} else {
						v.curLayer = 0
					}
					if v.curLayer == 0 && p.pacerStarted {
						p.wakePacer() // (exits once no layer is wanted)
					}
					p.mu.Unlock()
				}
				if cs, ok := v.dec.(video.ContainerColorSetter); ok {
					// the container's colour description backs up a
					// bitstream that leaves matrix/range unspecified
					cs.SetContainerColor(cfg.Color)
				}
				if err := v.dec.Configure(cfg.Config, cfg.Width, cfg.Height); err != nil {
					p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: "+err.Error())
					return
				}
			}
			p.mu.Lock()
			v.cfg = cfg
			p.mu.Unlock()
		}
		frames, err := v.dec.Decode(s)
		if err != nil {
			if errors.Is(err, video.ErrNeedKeyFrame) {
				continue
			}
			if errors.Is(err, video.ErrPlatformNotAllowed) {
				// the site may not use the hardware/OS decoder this
				// codec needs: no retries, ask the owner (prompt)
				if f := p.cfg.OnPlatformNeeded; f != nil {
					f(cfg.Codec)
				}
				p.fail(ErrSrcUnsupported, "DECODER_ERROR_NOT_SUPPORTED: hardware video decoding is not allowed for this site")
				return
			}
			errs++
			if errs >= maxDecodeErrors {
				p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: "+err.Error())
				return
			}
			continue
		}
		errs = 0
		for _, f := range frames {
			if f.Duration <= 0 {
				f.Duration = s.Duration
			}
			if f.Duration <= 0 && f.PTS > lastPTS {
				f.Duration = f.PTS - lastPTS
			}
			if f.Duration <= 0 || f.Duration > 10*time.Second {
				f.Duration = time.Second / 30
			}
			lastPTS = f.PTS
		}
		// frames are converted for painting on demand
		// (Player.CurrentFrame*): dropped frames never are, and frames
		// painted small are converted at that size
		conv := make([]*vframe, len(frames))
		for i, f := range frames {
			conv[i] = &vframe{yuv: f, pts: f.PTS, dur: f.Duration}
		}
		p.mu.Lock()
		if p.seekGen != gen {
			for _, vf := range conv {
				releaseV(vf)
			}
			p.mu.Unlock()
			continue
		}
		wasReady := v.ready
		p.pushLocked(v, conv, target)
		p.decoded += len(frames)
		surfAutonomous := p.realClock && v.curLayer != 0 && v.surfaceActive &&
			p.clockRun && p.seekDone == p.seekGen && p.lastReady >= HaveEnoughData && !p.hasRVFC
		notify := v.ready != wasReady || (len(conv) > 0 && !surfAutonomous)
		p.mu.Unlock()
		if notify {
			p.notify()
		}
	}
}

func (p *Player) pushFramesLocked(v *vtrack, frames []*video.Frame, target time.Duration) {
	conv := make([]*vframe, 0, len(frames))
	for _, f := range frames {
		if f.Duration <= 0 {
			f.Duration = time.Second / 30
		}
		conv = append(conv, &vframe{yuv: f, pts: f.PTS, dur: f.Duration})
	}
	p.pushLocked(v, conv, target)
}

// pushLocked queues decoded frames. Until the frame for the seek target
// is known, only the latest frame starting at or before the target is
// kept (the seek preroll).
func (p *Player) pushLocked(v *vtrack, frames []*vframe, target time.Duration) {
	for _, vf := range frames {
		v.maxEnd = max(v.maxEnd, vf.pts+vf.dur)
		if !v.ready {
			if vf.pts <= target {
				for _, o := range v.queue {
					releaseV(o)
				}
				v.queue = append(v.queue[:0], vf)
				if vf.pts+vf.dur > target {
					v.ready = true
				}
				continue
			}
			v.ready = true
		}
		// keep presentation order
		i := len(v.queue)
		for i > 0 && v.queue[i-1].pts > vf.pts {
			i--
		}
		if i > 0 && v.queue[i-1].pts == vf.pts {
			releaseV(v.queue[i-1])
			v.queue[i-1] = vf
			continue
		}
		v.queue = append(v.queue, nil)
		copy(v.queue[i+1:], v.queue[i:])
		v.queue[i] = vf
	}
	p.cond.Broadcast()
	if v.curLayer != 0 {
		p.wakePacer()
	}
}

// audioWorker decodes audio up to Config.AudioAhead ahead.
func (p *Player) audioWorker(a *atrack, _ uint64) {
	defer p.wg.Done()
	defer p.guardWorker("audio")
	errs := 0
	if p.cfg.OpenAudio != nil {
		p.wg.Add(1)
		go p.audioOut(a)
	}
	for {
		p.mu.Lock()
		for !p.closed && p.err == nil && (p.suspendAudioLocked() || a.seekGen == p.seekGen && (a.queued >= p.cfg.AudioAhead || len(a.queue) >= 512 || a.eos)) {
			p.waitLocked()
		}
		if p.closed || p.err != nil {
			p.mu.Unlock()
			return
		}
		gen, target, seq := p.seekGen, p.target, p.dataSeq
		reseek := a.seekGen != gen
		p.mu.Unlock()
		if reseek {
			if a.dec != nil {
				a.dec.Flush()
			}
			// pre-roll: start decoding a little earlier (Opus needs 80 ms
			// to converge after a seek)
			pre := a.cfg.SeekPreRoll
			if pre <= 0 && a.cfg.Codec == media.CodecOpus {
				pre = 80 * time.Millisecond
			}
			st := target - pre
			if st < 0 {
				st = 0
			}
			a.r.Seek(st)
			p.mu.Lock()
			a.queue, a.queued = nil, 0
			a.eos, a.ready, a.starved, a.outEnded = false, false, false, false
			a.seekGen = gen
			a.end = target
			p.mu.Unlock()
			continue
		}
		s, cfg, st := a.r.Next()
		switch st {
		case media.ReadWait:
			p.mu.Lock()
			a.starved = true
			for !p.closed && p.dataSeq == seq && p.seekGen == gen && p.err == nil {
				p.waitLocked()
			}
			p.mu.Unlock()
			p.notify()
			continue
		case media.ReadEOF:
			p.mu.Lock()
			if p.seekGen == gen {
				a.eos = true
				a.ready = true
			}
			p.cond.Broadcast()
			p.mu.Unlock()
			p.notify()
			continue
		case media.ReadError:
			p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: demuxer error")
			return
		}
		a.starved = false
		if cfg == nil {
			cfg = a.cfg
		}
		if a.dec == nil || cfg != a.cfg && (cfg.Codec != a.cfg.Codec || string(cfg.Config) != string(a.cfg.Config)) {
			if a.dec == nil || cfg.Codec != a.cfg.Codec {
				if a.dec != nil {
					a.dec.Close()
				}
				a.dec = audio.New(cfg.Codec)
				if a.dec == nil {
					p.fail(ErrSrcUnsupported, "DECODER_ERROR_NOT_SUPPORTED: no decoder for "+cfg.Codec)
					return
				}
			}
			if err := a.dec.Configure(cfg.Config, cfg.SampleRate, cfg.Channels); err != nil {
				p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: "+err.Error())
				return
			}
		}
		p.mu.Lock()
		a.cfg = cfg
		p.mu.Unlock()
		buf, err := a.dec.Decode(s)
		if err != nil {
			errs++
			if errs >= maxDecodeErrors {
				p.fail(ErrDecode, "PIPELINE_ERROR_DECODE: "+err.Error())
				return
			}
			continue
		}
		errs = 0
		if buf == nil || buf.Frames() == 0 || buf.SampleRate <= 0 || buf.Channels <= 0 || buf.Channels > media.MaxChannels {
			continue
		}
		// decoders may reuse their output buffer (the Opus decoder
		// does): the queue keeps its own copy
		buf = &audio.Buffer{PTS: buf.PTS, SampleRate: buf.SampleRate, Channels: buf.Channels, Layout: buf.Layout,
			Data: append([]float32(nil), buf.Data[:buf.Frames()*buf.Channels]...)}
		if s.DiscardFront > 0 {
			// MSE partial append window trimming: the sample's PTS is
			// already the trimmed start
			n := int(s.DiscardFront.Seconds()*float64(buf.SampleRate) + 0.5)
			if n >= buf.Frames() {
				continue
			}
			buf.Data = buf.Data[n*buf.Channels:]
			buf.PTS = s.PTS
		}
		// trim to the seek target
		if end := buf.PTS + buf.Duration(); end <= target {
			p.mu.Lock()
			if p.seekGen == gen {
				a.end = end
			}
			p.mu.Unlock()
			continue
		}
		if buf.PTS < target {
			skip := int((target - buf.PTS).Seconds() * float64(buf.SampleRate))
			if skip > 0 && skip < buf.Frames() {
				buf = &audio.Buffer{PTS: buf.PTS + time.Duration(int64(skip)*int64(time.Second)/int64(buf.SampleRate)),
					SampleRate: buf.SampleRate, Channels: buf.Channels, Layout: buf.Layout, Data: buf.Data[skip*buf.Channels:]}
			}
		}
		p.mu.Lock()
		if p.seekGen != gen {
			p.mu.Unlock()
			continue
		}
		wasReady := a.ready
		a.queue = append(a.queue, buf)
		a.queued += buf.Duration()
		a.end = buf.PTS + buf.Duration()
		a.maxEnd = max(a.maxEnd, a.end)
		a.ready = true
		// the element waits for readiness changes (a seek completes,
		// HAVE_ENOUGH_DATA) that happen as the queue fills
		tell := !wasReady || (p.seekDone != p.seekGen || p.lastReady < HaveEnoughData) && p.enoughLocked()
		p.cond.Broadcast()
		p.mu.Unlock()
		if tell {
			p.notify()
		}
	}
}

// suspendAudioLocked: audio keeps decoding while suspended for a hidden
// page (it is audible) but not when frozen.
func (p *Player) suspendAudioLocked() bool { return p.frozen }

// audioOut writes decoded audio to the output stream while the clock
// runs, applying gain and playback rate (resampling; pitch follows the
// rate).
func (p *Player) audioOut(a *atrack) {
	defer p.wg.Done()
	defer p.guardWorker("audio output")
	var outGen uint64
	var padBuf []float32
	var padFrames int64     // trailing silence frames written for the current EOS
	var padLastPlayed int64 // last Position observed while draining EOS
	var padAtProgress int64 // padFrames when padLastPlayed last advanced
	var padInit bool
	resetPad := func() {
		padFrames = 0
		padLastPlayed = 0
		padAtProgress = 0
		padInit = false
	}
	for {
		p.mu.Lock()
		needDrain := func() bool {
			return p.clockRun && a.eos && len(a.queue) == 0 && a.out != nil && !a.outEnded && !a.outFail &&
				a.seekGen == p.seekGen && outGen == p.seekGen
		}
		for !p.closed && p.err == nil && !(p.clockRun && len(a.queue) > 0 && a.seekGen == p.seekGen && !a.outFail) &&
			!(a.out != nil && outGen != p.seekGen) && !needDrain() {
			p.waitLocked()
		}
		if p.closed || p.err != nil {
			p.mu.Unlock()
			return
		}
		if a.out != nil && outGen != p.seekGen {
			out := a.out
			outGen = p.seekGen
			a.segs = nil
			p.mu.Unlock()
			resetPad()
			out.Flush()
			played, _ := out.Position()
			p.mu.Lock()
			a.written = played
			p.mu.Unlock()
			continue
		}
		if needDrain() {
			// End of stream: keep feeding short chunks of trailing silence
			// (not counted in a.written) until the device's played position
			// reaches a.written. A single fixed pad is not enough when a
			// device consumes whole periods larger than the pad or when a
			// server (PulseAudio/PipeWire) subtracts sink latency from its
			// read index and stops advancing on underrun.
			out, rate, ch, written := a.out, a.outRate, a.outCh, a.written
			p.mu.Unlock()
			played, _ := out.Position()
			if !padInit {
				padInit = true
				padLastPlayed = played
				padAtProgress = 0
			} else if played > padLastPlayed {
				padLastPlayed = played
				padAtProgress = padFrames
			}
			// Bound against a stalled device clock that accepts silence
			// without advancing Position (e.g. absurd reported sink
			// latency): hand over to the wall clock so playback still ends.
			maxNoProgress := int64(rate) * 2
			maxTotalPad := int64(rate) * 10
			stalled := rate > 0 && (padFrames-padAtProgress >= maxNoProgress || padFrames >= maxTotalPad)
			if played >= written || stalled || rate <= 0 || ch <= 0 {
				p.mu.Lock()
				if a.out == out && a.seekGen == p.seekGen && outGen == p.seekGen &&
					a.eos && len(a.queue) == 0 && !a.outEnded {
					p.rebaseWallLocked()
					a.outEnded = true
				}
				p.mu.Unlock()
				resetPad()
				p.notify()
				continue
			}
			chunkFrames := max(1, rate/50) // 20 ms
			ns := chunkFrames * ch
			if cap(padBuf) < ns {
				padBuf = make([]float32, ns)
			}
			pad := padBuf[:ns]
			clear(pad)
			t0 := time.Now()
			if _, err := out.Write(pad); err != nil {
				p.mu.Lock()
				if a.out == out {
					a.out = nil
					a.outFail = true
					p.rebaseWallLocked()
				}
				p.mu.Unlock()
				resetPad()
				out.Close()
				p.notify()
				continue
			}
			padFrames += int64(chunkFrames)
			// Pace briefly if an unbounded/non-blocking stream accepted over
			// 1 s of silence without advancing Position yet.
			chunkDur := time.Duration(chunkFrames) * time.Second / time.Duration(rate)
			if time.Since(t0) < chunkDur/4 && padFrames-padAtProgress > int64(rate) {
				t := time.NewTimer(10 * time.Millisecond)
				select {
				case <-t.C:
				case <-p.done:
					t.Stop()
					return
				}
			}
			continue
		}
		outGen = p.seekGen
		resetPad()
		buf := a.queue[0]
		a.queue = a.queue[1:]
		a.queued -= buf.Duration()
		a.writing = true
		rate := p.rate
		gain := float32(p.volume)
		if p.muted {
			gain = 0
		}
		out := a.out
		reopen := out == nil || a.outRate != buf.SampleRate || a.outCh != buf.Channels || a.reopen
		a.reopen = false
		p.cond.Broadcast()
		p.mu.Unlock()
		if reopen {
			if out != nil {
				out.Close()
			}
			o, err := p.cfg.OpenAudio(buf.SampleRate, buf.Channels)
			p.mu.Lock()
			if err != nil || o == nil {
				a.out = nil
				a.outFail = true
				a.writing = false
				p.rebaseWallLocked()
				p.mu.Unlock()
				continue
			}
			a.out, a.outRate, a.outCh = o, buf.SampleRate, buf.Channels
			played, _ := o.Position()
			a.written = played
			a.segs = nil
			if !p.clockRun {
				o.Pause()
			}
			p.mu.Unlock()
			out = o
		}
		data := stretch(buf.Data, buf.Channels, rate)
		if gain != 1 {
			for i := range data {
				data[i] *= gain
			}
		}
		p.mu.Lock()
		a.writing = false
		if p.seekGen != outGen {
			p.mu.Unlock()
			continue
		}
		a.segs = append(a.segs, aseg{frame0: a.written, pts: buf.PTS, rate: rate})
		if len(a.segs) > 64 {
			a.segs = append(a.segs[:0], a.segs[len(a.segs)-32:]...)
		}
		a.written += int64(len(data) / buf.Channels)
		p.mu.Unlock()
		if _, err := out.Write(data); err != nil {
			p.mu.Lock()
			if a.out == out {
				a.out = nil
				a.outFail = true
				p.rebaseWallLocked()
			}
			p.mu.Unlock()
			out.Close()
			p.notify()
		}
	}
}

// rebaseWallLocked switches the clock to the wall clock at its current
// value (the audio output went away).
func (p *Player) rebaseWallLocked() {
	if !p.clockRun {
		return
	}
	now := p.cfg.Now()
	t := p.clockLocked(now)
	p.anchorMedia, p.anchorWall = t, now
}

// stretch resamples interleaved audio by 1/rate (linear interpolation);
// rate 1 returns the input.
func stretch(in []float32, ch int, rate float64) []float32 {
	if rate == 1 || rate <= 0 || ch <= 0 || math.IsNaN(rate) || math.IsInf(rate, 0) {
		return in
	}
	rate = max(0.0625, min(16, rate))
	n := len(in) / ch
	if n <= 0 {
		return nil
	}
	m := int(float64(n) / rate)
	if m <= 0 {
		return nil
	}
	if m > 16*n {
		m = 16 * n
	}
	out := make([]float32, m*ch)
	for i := 0; i < m; i++ {
		pos := float64(i) * rate
		j := int(pos)
		fr := float32(pos - float64(j))
		if j >= n-1 {
			j, fr = n-1, 0
		}
		for c := 0; c < ch; c++ {
			x0 := in[j*ch+c]
			x1 := x0
			if j+1 < n {
				x1 = in[(j+1)*ch+c]
			}
			out[i*ch+c] = x0 + (x1-x0)*fr
		}
	}
	return out
}
