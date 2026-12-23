package vp8enc

import (
	"errors"
	"fmt"
	"math"
	"runtime"
	"sync"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

// Limits.
const (
	// MaxDimension is VP8's 14-bit frame size limit.
	MaxDimension = 16383
	// MaxPixels bounds the frame area (memory: about 10 bytes per pixel
	// for the source, the reconstruction and three references).
	MaxPixels = 4096 * 4096
	// MaxThreads bounds the row workers.
	MaxThreads = 16
)

// Encoder is a real-time VP8 encoder. It implements video.Encoder and is
// driven by one goroutine.
type Encoder struct {
	cfg       video.EncoderConfig
	hasCfg    bool
	closed    bool
	threads   int
	width     int
	height    int
	mbCols    int
	mbRows    int
	log2Parts int

	rc        rateControl
	speed     int
	autoSpeed bool
	encTime   float64 // smoothed encode time per frame (s)
	speedHold int     // frames before the next automatic speed change
	fixedQ    int     // >= 0: constant quantiser (tests, tools)
	keyPeriod int     // frames between periodic key frames (0 = never)
	gfPeriod  int     // frames between golden refreshes

	frames   []*frame // buffer pool
	refs     [4]*frame
	src      *frame
	mbs      []mbInfo
	mvA, mvB []mv // previous / current vectors (search starts)

	fe        frameEnc
	out       video.EncodedFrame
	buf       []byte
	needKey   bool
	recover   bool // next frame predicts from golden only
	frameNum  int  // frames since the last key frame
	layerIdx  int  // position in the temporal pattern
	sinceGold int
	lfLevel   int
}

// New returns an unconfigured encoder.
func New() *Encoder {
	return &Encoder{fixedQ: -1, lfLevel: -1, autoSpeed: true, speed: 1}
}

// layerFrame describes one position of a temporal pattern.
type layerFrame struct {
	tid       int
	updLast   bool
	updAlt    bool
	useAlt    bool
	sync      bool
	droppable bool
}

// Temporal patterns (WebRTC L1T1..L1T3). Golden is the long-term
// reference, refreshed periodically by base layer frames only, so every
// layer may predict from it.
var patterns = [4][]layerFrame{
	1: {{tid: 0, updLast: true}},
	2: {
		{tid: 0, updLast: true},
		{tid: 1, sync: true, droppable: true},
	},
	3: {
		{tid: 0, updLast: true},
		{tid: 2, sync: true, droppable: true},
		{tid: 1, updAlt: true, sync: true},
		{tid: 2, useAlt: true, droppable: true},
	},
}

// Bit budget weights per pattern position (sum = pattern length): WebRTC
// splits L1T2 60/40 and L1T3 40/20/40 between the layers.
var layerWeights = [4][]float64{
	1: {1},
	2: {1.2, 0.8},
	3: {1.6, 0.8, 0.8, 0.8},
}

// Configure implements video.Encoder.
func (e *Encoder) Configure(c video.EncoderConfig) (err error) {
	defer video.Guard(&err, func() { e.hasCfg = false })
	if e.closed {
		return errors.New("vp8enc: encoder closed")
	}
	if c.Width <= 0 || c.Height <= 0 || c.Width > MaxDimension || c.Height > MaxDimension ||
		c.Width > media.MaxVideoWidth || c.Height > media.MaxVideoHeight || c.Width*c.Height > MaxPixels {
		return fmt.Errorf("%w: vp8enc: size %dx%d", video.ErrUnsupported, c.Width, c.Height)
	}
	if c.FPS < 0 || c.FPS > 240 || math.IsNaN(c.FPS) || c.StartBitrate < 0 || c.MinBitrate < 0 || c.MaxBitrate < 0 {
		return fmt.Errorf("%w: vp8enc: rates", video.ErrUnsupported)
	}
	if c.TemporalLayers < 1 {
		c.TemporalLayers = 1
	}
	if c.TemporalLayers > 3 {
		return fmt.Errorf("%w: vp8enc: %d temporal layers", video.ErrUnsupported, c.TemporalLayers)
	}
	if c.FPS == 0 {
		c.FPS = 30
	}
	sizeChanged := !e.hasCfg || c.Width != e.width || c.Height != e.height
	layersChanged := !e.hasCfg || c.TemporalLayers != e.cfg.TemporalLayers
	e.cfg = c
	e.threads = max(1, min(MaxThreads, c.Threads))
	bitrate := c.StartBitrate
	if bitrate == 0 {
		bitrate = defaultBitrate(c.Width, c.Height, c.FPS)
	}
	if c.MaxBitrate > 0 {
		bitrate = min(bitrate, c.MaxBitrate)
	}
	if c.MinBitrate > 0 {
		bitrate = max(bitrate, c.MinBitrate)
	}
	if !e.hasCfg {
		e.rc.init(bitrate, c.FPS)
	} else {
		e.rc.setRates(bitrate, c.FPS)
	}
	if sizeChanged {
		e.width, e.height = c.Width, c.Height
		e.mbCols, e.mbRows = (c.Width+15)>>4, (c.Height+15)>>4
		aw, ah := e.mbCols*16, e.mbRows*16
		e.frames = e.frames[:0]
		e.refs = [4]*frame{}
		e.src = newFrame(aw, ah)
		n := (e.mbCols + 1) * (e.mbRows + 1)
		e.mbs = make([]mbInfo, n)
		e.mvA = make([]mv, n)
		e.mvB = make([]mv, n)
		e.lfLevel = -1
		e.fe = frameEnc{}
	}
	if sizeChanged || layersChanged {
		e.needKey = true
	}
	e.log2Parts = partitionsFor(e.mbRows, e.threads, c.Width*c.Height)
	e.gfPeriod = max(30, int(c.FPS*3))
	e.hasCfg = true
	return nil
}

// defaultBitrate picks a start bitrate from the size and frame rate (about
// 0.1 bit per pixel at 30 fps).
func defaultBitrate(w, h int, fps float64) int {
	return max(50000, int(float64(w*h)*fps*0.1))
}

// partitionsFor chooses the number of token partitions (log2): enough for
// the decoder to thread large frames, never more than the rows.
func partitionsFor(rows, threads, pixels int) int {
	n := 0
	switch {
	case pixels >= 1280*720:
		n = 2
	case pixels >= 640*360:
		n = 1
	}
	for (1<<n) < threads && n < 3 {
		n++
	}
	for n > 0 && 1<<n > rows {
		n--
	}
	return n
}

// SetRates implements video.Encoder.
func (e *Encoder) SetRates(bitrate int, fps float64) {
	if bitrate <= 0 || fps < 0 || fps > 240 || math.IsNaN(fps) {
		return
	}
	if fps == 0 {
		fps = e.rc.fps
	}
	if e.cfg.MaxBitrate > 0 {
		bitrate = min(bitrate, e.cfg.MaxBitrate)
	}
	if e.cfg.MinBitrate > 0 {
		bitrate = max(bitrate, e.cfg.MinBitrate)
	}
	e.rc.setRates(bitrate, fps)
}

// SetSpeed selects the speed/quality trade-off: 0 (best) to 3 (fastest).
// A negative value selects automatic speed (the default): the encoder
// speeds up when encoding takes more than about 60 % of the frame interval
// and slows down again below about 30 %.
func (e *Encoder) SetSpeed(s int) {
	e.autoSpeed = s < 0
	if s >= 0 {
		e.speed = clampInt(s, 0, 3)
	}
}

// adaptSpeed updates the automatic speed from the time one frame took.
func (e *Encoder) adaptSpeed(d time.Duration) {
	if !e.autoSpeed {
		return
	}
	budget := 1 / e.rc.fps
	t := d.Seconds()
	if e.encTime == 0 {
		e.encTime = t
	} else {
		e.encTime += (t - e.encTime) * 0.1
	}
	e.speedHold--
	switch {
	case e.encTime > 0.6*budget && e.speed < 3 && e.speedHold <= 0:
		e.speed++
		e.speedHold = 10
		e.encTime *= 0.75 // expected effect, avoids stepping twice
	case e.encTime < 0.3*budget && e.speed > 0 && e.speedHold <= 0:
		e.speed--
		e.speedHold = 60
		e.encTime *= 1.3
	}
}

// SetFixedQ makes the encoder use quantiser index q (0..127) for every
// frame instead of rate control; q < 0 restores rate control.
func (e *Encoder) SetFixedQ(q int) { e.fixedQ = min(q, 127) }

// SetKeyFramePeriod requests a key frame every n frames (0 = only on
// request).
func (e *Encoder) SetKeyFramePeriod(n int) { e.keyPeriod = max(0, n) }

// RequestRecovery makes the next frame predict from the golden frame only
// (a cheaper alternative to a key frame after the receiver lost a frame
// that the golden frame does not depend on).
func (e *Encoder) RequestRecovery() { e.recover = true }

// Close implements video.Encoder.
func (e *Encoder) Close() {
	e.closed = true
	e.hasCfg = false
	e.frames = nil
	e.refs = [4]*frame{}
	e.src = nil
	e.fe = frameEnc{}
}

// getFrame returns a buffer that no reference slot holds.
func (e *Encoder) getFrame() *frame {
	for _, f := range e.frames {
		if f != e.refs[refLast] && f != e.refs[refGolden] && f != e.refs[refAltRef] {
			return f
		}
	}
	f := newFrame(e.mbCols*16, e.mbRows*16)
	e.frames = append(e.frames, f)
	return f
}

// Encode implements video.Encoder.
func (e *Encoder) Encode(f *video.Frame, forceKey bool) (out *video.EncodedFrame, err error) {
	defer video.Guard(&err, func() {
		out = nil
		e.needKey = true
		e.fe = frameEnc{}
	})
	if e.closed {
		return nil, errors.New("vp8enc: encoder closed")
	}
	if !e.hasCfg {
		return nil, errors.New("vp8enc: encoder not configured")
	}
	if err := video.CheckI420(f, e.width, e.height); err != nil {
		return nil, err
	}
	key := forceKey || e.needKey || e.refs[refLast] == nil ||
		(e.keyPeriod > 0 && e.frameNum >= e.keyPeriod)
	pat := patterns[e.cfg.TemporalLayers]
	if key || e.recover {
		e.layerIdx = 0
	}
	lfr := pat[e.layerIdx%len(pat)]
	kind := kindBase
	if key {
		kind = kindKey
	} else if lfr.tid > 0 {
		kind = kindUpper
	}
	if !key && e.fixedQ < 0 && e.rc.shouldDrop() {
		e.rc.drop()
		e.layerIdx++
		return nil, nil
	}
	refreshGolden := !key && lfr.tid == 0 && e.sinceGold >= e.gfPeriod
	weight := layerWeights[e.cfg.TemporalLayers][e.layerIdx%len(pat)]
	if refreshGolden {
		weight *= 1.5
	}
	mbs := e.mbCols * e.mbRows
	target := e.rc.target(kind, weight)
	q := e.fixedQ
	if q < 0 {
		q = e.rc.pickQ(target, kind, mbs)
	}
	e.src.loadSource(f, e.width, e.height)
	start := time.Now()
	var data []byte
	for attempt := 0; ; attempt++ {
		data, err = e.encodeFrame(key, q, lfr, refreshGolden)
		if err == errFrameTooLarge && !e.fe.noBPred {
			// The modes do not fit the first partition: retry without
			// B_PRED (16x16 modes cost a few bits per macroblock).
			e.fe.noBPred = true
			data, err = e.encodeFrame(key, q, lfr, refreshGolden)
		}
		e.fe.noBPred = false
		if err != nil {
			return nil, err
		}
		bits := float64(len(data) * 8)
		// A key frame far off its target is re-encoded once.
		if key && e.fixedQ < 0 && attempt == 0 && (bits > 1.5*target && q < e.rc.maxQ || bits < target/3 && q > e.rc.minQ) {
			e.rc.update(bits, q, kind, mbs)
			e.rc.level += bits - e.rc.frameBits() // undo the buffer accounting
			e.rc.frames--
			q = e.rc.pickQ(target, kind, mbs)
			continue
		}
		if !key && e.fixedQ < 0 && e.rc.overshoot(bits, target) {
			e.rc.penalize(bits, q, kind, mbs)
			e.rc.drop()
			e.layerIdx++
			return nil, nil
		}
		if e.fixedQ < 0 {
			e.rc.update(bits, q, kind, mbs)
		}
		break
	}
	e.adaptSpeed(time.Since(start))
	// Commit: reference updates.
	rec := e.fe.rec
	if key {
		e.refs[refLast], e.refs[refGolden], e.refs[refAltRef] = rec, rec, rec
		e.frameNum = 0
		e.sinceGold = 0
	} else {
		if e.fe.refreshLast {
			e.refs[refLast] = rec
		}
		if e.fe.refreshGolden {
			e.refs[refGolden] = rec
			e.sinceGold = 0
		}
		if e.fe.refreshAlt {
			e.refs[refAltRef] = rec
		}
	}
	e.mvA, e.mvB = e.mvB, e.mvA
	e.lfLevel = e.fe.filterLevel
	e.needKey = false
	e.recover = false
	e.frameNum++
	e.sinceGold++
	e.layerIdx++
	e.buf = data
	e.out = video.EncodedFrame{
		Data:       data,
		Key:        key,
		PTS:        f.PTS,
		Width:      e.width,
		Height:     e.height,
		TemporalID: lfr.tid,
		LayerSync:  !key && lfr.sync,
		Droppable:  !key && !e.fe.refreshLast && !e.fe.refreshGolden && !e.fe.refreshAlt,
		QP:         q,
	}
	if key {
		e.out.TemporalID = 0
	}
	return &e.out, nil
}

// encodeFrame encodes the loaded source as one frame and returns the
// bitstream (e.fe.rec holds the filtered reconstruction).
func (e *Encoder) encodeFrame(key bool, q int, lfr layerFrame, refreshGolden bool) ([]byte, error) {
	fe := &e.fe
	fe.key = key
	fe.width, fe.height = e.width, e.height
	fe.mbCols, fe.mbRows = e.mbCols, e.mbRows
	fe.log2Parts = e.log2Parts
	fe.speed = e.speed
	fe.src = e.src
	fe.rec = e.getFrame()
	fe.mbs = e.mbs
	fe.prevMV = e.mvA
	fe.mvOut = e.mvB
	if key {
		clear(fe.mvOut)
	}
	fe.q = &quantizers[clampQ(q)]
	fe.refreshLast = key || lfr.updLast
	fe.refreshGolden = key || refreshGolden
	fe.refreshAlt = key || lfr.updAlt
	fe.refs = e.refs
	fe.useRef = [4]bool{}
	fe.primary = refLast
	if !key {
		if e.recover {
			// Recovery: predict from the golden frame only.
			fe.primary = refGolden
			fe.useRef[refGolden] = true
		} else {
			fe.useRef[refLast] = true
			fe.useRef[refGolden] = e.refs[refGolden] != e.refs[refLast]
			fe.useRef[refAltRef] = lfr.useAlt && e.refs[refAltRef] != e.refs[refLast] &&
				e.refs[refAltRef] != e.refs[refGolden]
		}
	}
	fe.setupParams()
	if err := fe.run(e.threads); err != nil {
		return nil, err
	}
	fe.filterLevel = fe.pickFilterLevel(e.lfLevel)
	fe.lf.setup(fe.filterLevel, key)
	fe.runFilter(e.threads)
	fe.rec.extend()
	var fp frameProbs
	fe.computeProbs(&fp)
	if key {
		fe.probs = frameProbs{} // inter frames start from default estimates
	} else {
		fe.probs = fp
	}
	data, err := fe.assemble(e.buf, &fp, e.threads > 1)
	if err != nil {
		return nil, err
	}
	if len(data) > media.MaxSampleSize {
		return nil, video.ErrTooLarge
	}
	return data, nil
}

// frameEnc is the state of one frame being encoded.
type frameEnc struct {
	key            bool
	width, height  int
	mbCols, mbRows int
	log2Parts      int
	speed          int

	src, rec *frame
	refs     [4]*frame
	useRef   [4]bool
	primary  uint8 // reference searched with motion estimation
	mbs      []mbInfo
	prevMV   []mv
	mvOut    []mv
	aboveCtx [][9]uint8
	tokens   [][]token

	q               *quantizer
	lambda          int32
	refCost         [4]int32
	bpredHeaderCost int32
	bpredThreshold  int32
	staticThreshold int32
	intraThreshold  int32
	earlyExit       int32
	searchRange     int
	subpel          int

	refreshLast, refreshGolden, refreshAlt bool
	noBPred                                bool // fallback when the modes overflow the first partition

	filterLevel int
	lf          loopFilter
	lfScratch   []byte
	counts      [numCtx][11][2]uint32
	probs       frameProbs // of the previous frame (reference cost estimates)

	firstEnc boolEncoder
	firstBuf []byte
	partEnc  [8]boolEncoder
	partBuf  [8][]byte

	works []*mbWork
	rows  rowSync
}

// lambdaScale multiplies the quantiser step into the rate weight
// (distortion units per bit, in 1/16).
const lambdaScale = 3

// setupParams derives the per-frame decision parameters.
func (fe *frameEnc) setupParams() {
	acq := acQLookup[fe.q.qi]
	fe.lambda = max(1, acq*lambdaScale/16)
	pI, pL, pG := uint8(30), uint8(220), uint8(128)
	if fe.probs.nIntra+fe.probs.nLast+fe.probs.nGolden+fe.probs.nAlt > 0 {
		pI, pL, pG = fe.probs.intra, fe.probs.last, fe.probs.golden
	}
	fe.refCost[refIntra] = costBool(false, pI)
	fe.refCost[refLast] = costBool(true, pI) + costBool(false, pL)
	fe.refCost[refGolden] = costBool(true, pI) + costBool(true, pL) + costBool(false, pG)
	fe.refCost[refAltRef] = costBool(true, pI) + costBool(true, pL) + costBool(true, pG)
	if fe.key {
		fe.bpredHeaderCost = treeCost(kfYmodeCT, kfYmodeProbs[:], modeBPred)
	} else {
		fe.bpredHeaderCost = treeCost(ymodeCT, defaultYmodeProbs[:], modeBPred) + fe.refCost[refIntra]
	}
	// Thresholds in SATD/2 (about SAD) units over a 16x16 block.
	fe.bpredThreshold = 256 * acq / 16
	fe.staticThreshold = 256 * acq / 24
	switch fe.speed {
	case 0:
		fe.intraThreshold = 0
	case 1, 2:
		fe.intraThreshold = 256 * acq / 6
	default:
		fe.intraThreshold = 256 * acq / 3
	}
	fe.earlyExit = 256 * acq / 32
	fe.searchRange = 32
	fe.subpel = 2
	if fe.speed >= 3 {
		fe.subpel = 1
	}
	if cap(fe.aboveCtx) < fe.mbCols {
		fe.aboveCtx = make([][9]uint8, fe.mbCols)
	}
	fe.aboveCtx = fe.aboveCtx[:fe.mbCols]
	clear(fe.aboveCtx)
	if len(fe.tokens) < fe.mbRows {
		fe.tokens = make([][]token, fe.mbRows)
	}
	fe.tokens = fe.tokens[:fe.mbRows]
}

// encodeRow encodes macroblock row r with scratch w; wait is called
// before each macroblock with the column (wavefront dependency).
func (fe *frameEnc) encodeRow(w *mbWork, r int, wait func(c int), done func(c int)) {
	w.toks = fe.tokens[r][:0]
	w.left = [9]uint8{}
	for c := 0; c < fe.mbCols; c++ {
		if wait != nil {
			wait(c)
		}
		fe.encodeMB(w, r, c)
		if done != nil {
			done(c)
		}
	}
	fe.tokens[r] = w.toks
}

// run encodes all macroblocks, row-parallel with threads workers.
func (fe *frameEnc) run(threads int) error {
	threads = min(threads, fe.mbRows)
	for len(fe.works) < max(1, threads) {
		fe.works = append(fe.works, &mbWork{})
	}
	if threads <= 1 {
		for r := 0; r < fe.mbRows; r++ {
			fe.encodeRow(fe.works[0], r, nil, nil)
		}
		return nil
	}
	// Wavefront: macroblock (r, c) needs (r-1, c+1) (above-right pixels,
	// neighbour vectors and token contexts).
	fe.rows.reset(fe.mbRows)
	parallelRows(threads, fe.mbRows, func(wk, r int) {
		w := fe.works[wk]
		fe.encodeRow(w, r,
			func(c int) {
				if r > 0 {
					fe.rows.waitFor(r-1, min(c+2, fe.mbCols))
				}
			},
			func(c int) { fe.rows.set(r, c+1) })
	}, fe.rows.abort)
	return nil
}

// runFilter applies the loop filter to the reconstruction.
func (fe *frameEnc) runFilter(threads int) {
	if fe.filterLevel == 0 {
		return
	}
	threads = min(threads, fe.mbRows)
	if threads <= 1 {
		for r := 0; r < fe.mbRows; r++ {
			fe.filterRow(r)
		}
		return
	}
	// Wavefront: filtering (r, c) reads pixels (r-1, c+1) writes.
	fe.rows.reset(fe.mbRows)
	f := fe.rec
	stride := fe.mbCols + 1
	parallelRows(threads, fe.mbRows, func(_, r int) {
		for c := 0; c < fe.mbCols; c++ {
			if r > 0 {
				fe.rows.waitFor(r-1, min(c+2, fe.mbCols))
			}
			fe.lf.filterMB(&fe.mbs[(r+1)*stride+1+c], &f.y, &f.u, &f.v, r, c, false)
			fe.rows.set(r, c+1)
		}
	}, fe.rows.abort)
}

// parallelRows runs fn(worker, row) for every row on n goroutines, rows
// claimed in increasing order (so a wavefront cannot deadlock). A panic
// in a worker is re-raised on the caller.
func parallelRows(n, rows int, fn func(worker, row int), abort func()) {
	var mu sync.Mutex
	next := 0
	var perr any
	var wg sync.WaitGroup
	for k := 0; k < n; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					mu.Lock()
					if perr == nil {
						perr = r
					}
					next = rows // stop claiming
					mu.Unlock()
					abort() // wake workers waiting on this one
				}
			}()
			for {
				mu.Lock()
				if perr != nil || next >= rows {
					mu.Unlock()
					return
				}
				r := next
				next++
				mu.Unlock()
				fn(k, r)
			}
		}(k)
	}
	wg.Wait()
	if perr != nil {
		panic(perr)
	}
}

// rowSync tracks per-row progress for wavefront processing.
type rowSync struct {
	mu       sync.Mutex
	cond     *sync.Cond
	progress []int
	aborted  bool
}

func (s *rowSync) reset(rows int) {
	if s.cond == nil {
		s.cond = sync.NewCond(&s.mu)
	}
	s.mu.Lock()
	if cap(s.progress) < rows {
		s.progress = make([]int, rows)
	}
	s.progress = s.progress[:rows]
	clear(s.progress)
	s.aborted = false
	s.mu.Unlock()
}

func (s *rowSync) set(r, v int) {
	s.mu.Lock()
	s.progress[r] = v
	s.mu.Unlock()
	s.cond.Broadcast()
}

// errAborted unwinds workers waiting on a row whose worker panicked.
var errAborted = errors.New("vp8enc: row worker aborted")

func (s *rowSync) abort() {
	s.mu.Lock()
	s.aborted = true
	s.mu.Unlock()
	s.cond.Broadcast()
}

func (s *rowSync) waitFor(r, v int) {
	for spin := 0; spin < 64; spin++ {
		s.mu.Lock()
		ok, ab := s.progress[r] >= v, s.aborted
		s.mu.Unlock()
		if ok {
			return
		}
		if ab {
			panic(errAborted)
		}
		runtime.Gosched()
	}
	s.mu.Lock()
	for s.progress[r] < v && !s.aborted {
		s.cond.Wait()
	}
	ab := s.aborted && s.progress[r] < v
	s.mu.Unlock()
	if ab {
		panic(errAborted)
	}
}
