package av1

import (
	"slices"
	"sync"
	"sync/atomic"

	"browser/imagecodec/internal/avif/av1/post"
	"browser/imagecodec/internal/common"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// Intra-frame pipelining (VideoDecoder with Threads > 1).
//
// Parsing a block (mode info, motion vectors, coefficients) never reads
// reconstructed samples, so every tile is decoded in two stages:
//
//   - parse: one goroutine per tile runs the block syntax in tile order
//     (the symbol decoder and CDF adaptation are serial within a tile). It
//     writes the frame's mode info arrays as before and records, per
//     superblock row, the block state reconstruction needs (blockRec) and
//     the coefficients (packed, non-zero only).
//   - reconstruct: prediction plus inverse transform from those records,
//     one task per (tile, superblock row), in a wavefront: superblock c of
//     row r starts once row r has been parsed past c and row r-1 has been
//     reconstructed past c+1. The 1-superblock lag covers the intra edge
//     (above-right samples reach at most 64 samples, the largest transform,
//     past the block, i.e. into superblock c+1 for 64x64 and 128x128
//     superblocks); inter prediction and OBMC read only reference frames and
//     parsed mode info.
//
// Frames with allow_intrabc (prediction from the current frame up to
// 256 samples behind, in decode order) and single-threaded decoding keep
// the interleaved spec order (modeBoth). The post filters run after the
// last tile group as before (row-parallel inside package post).
//
// Scheduling: tasks are handed out in a fixed order, the parse tasks first,
// then the reconstruction tasks by superblock row. A task only ever waits
// for tasks handed out before it (parse never waits), so a fixed pool of
// goroutines cannot deadlock.

const (
	modeBoth  = iota // parse and reconstruct each block in turn (spec order)
	modeParse        // parse only: record block state and coefficients
	modeRecon        // reconstruct from the records
)

// blockRec flags.
const (
	bfHasChroma = 1 << iota
	bfAvailU
	bfAvailL
	bfAvailUChroma
	bfAvailLChroma
	bfSkip
	bfLossless
	bfIsInter
	bfFilterIntra
	bfWedgeInterIntra
	bfLocalValid
	bfInterIntra
	bfPalette
)

// blockRec is the state of one parsed block that its reconstruction reads
// (the tileState fields of the current block).
type blockRec struct {
	miRow, miCol                             int32
	warp                                     [6]int32 // LocalWarpParams
	flags                                    uint16
	miSize, txSize, yMode, uvMode            uint8
	segmentID, qIndex                        uint8
	angleY, angleUV, cflU, cflV              int8
	filterIntraMode, palY, palUV             uint8
	interintraMode, motionMode, compoundType uint8
	wedgeIndex, wedgeSign, maskType          uint8
	refFrame                                 [2]int8
}

// sbRow holds the records of one superblock row of one tile.
type sbRow struct {
	blocks []blockRec
	// coefs: per transform block (in residual order, skipped blocks have
	// none) a header eob | txType<<11 | n<<15 followed by n non-zero
	// coefficients value<<10 | position.
	coefs []int32
	// pal: per palette block (in order) the 3x8 colors then the Y color
	// map (block width x height) and the UV map.
	pal []uint16
	// sbEnd[c] is the end of superblock c's blocks in blocks.
	sbEnd []int32

	// Guarded by pipeState.mu.
	parsed, recon int // superblocks done
	pubBlocks     []blockRec
	pubCoefs      []int32
	pubPal        []uint16
	cond          sync.Cond
}

// pipeTile is one tile of the tile group being decoded.
type pipeTile struct {
	job                                        tileJob
	tileRow, tileCol                           int
	miRowStart, miRowEnd, miColStart, miColEnd int
	rowBase, nRows, nCols                      int
}

// Task kinds.
const (
	taskParse   = iota // parse tile a
	taskRecon          // reconstruct superblock row b of tile a
	taskLFV            // post.Rows.LoopFilterV(a, b)
	taskLFH            // post.Rows.LoopFilterH(a, b)
	taskCdefDir        // post.Rows.CdefDirections(a)
	taskCdef           // post.Rows.Cdef(a, b)
	taskLR             // post.Rows.Restore(a, b)
)

// pipeTask is one task of a pipelined tile group.
type pipeTask struct {
	kind, a, b int
	miRow      int // sort key of reconstruction tasks
	taken      bool
}

// pipeState is the shared state of one pipelined tile group. The task
// list is in priority order (parse first, then top to bottom); a free
// worker takes the first task that is ready. Only reconstruction tasks
// wait inside (for parse progress and the row above, both of which are
// tasks already started), so the pool cannot deadlock.
type pipeState struct {
	mu    sync.Mutex
	sched sync.Cond // a task may have become ready
	tiles []pipeTile
	rows  []*sbRow
	tasks []pipeTask
	first int // tasks before first are all taken
	abort atomic.Bool

	// Post filtering (nil post: the post filters run after the frame).
	post      *post.Rows
	tileCols  int   // tiles per frame row (all of them are in the group)
	bandTiles []int // tiles that finished reconstructing each band
	// Finished post tasks: lfv, lfh, cdef per band and plane
	// ([band*3+plane]), cdefDir per band.
	lfv, lfh, cdef []bool
	cdefDir        []bool
	running        int // tasks taken and not finished
}

// waitParsed blocks until row has n superblocks parsed and returns its
// published records.
func (p *pipeState) waitParsed(d *decoder, row *sbRow, n int) ([]blockRec, []int32, []uint16) {
	p.mu.Lock()
	for row.parsed < n && !p.abort.Load() {
		row.cond.Wait()
	}
	b, c, pl := row.pubBlocks, row.pubCoefs, row.pubPal
	p.mu.Unlock()
	if p.abort.Load() {
		d.fail(errFormat("aborted"))
	}
	return b, c, pl
}

// waitRecon blocks until row has n superblocks reconstructed.
func (p *pipeState) waitRecon(d *decoder, row *sbRow, n int) {
	p.mu.Lock()
	for row.recon < n && !p.abort.Load() {
		row.cond.Wait()
	}
	p.mu.Unlock()
	if p.abort.Load() {
		d.fail(errFormat("aborted"))
	}
}

func (p *pipeState) stop() {
	p.mu.Lock()
	p.abort.Store(true)
	for _, r := range p.rows {
		r.cond.Broadcast()
	}
	p.sched.Broadcast()
	p.mu.Unlock()
}

// ready reports whether task t can start (p.mu held).
func (p *pipeState) ready(t *pipeTask) bool {
	nb := len(p.cdefDir)
	switch t.kind {
	case taskParse:
		return true
	case taskRecon:
		pt := &p.tiles[t.a]
		row := p.rows[pt.rowBase+t.b]
		if row.parsed < 1 {
			return false
		}
		return t.b == 0 || p.rows[pt.rowBase+t.b-1].recon >= min(2, pt.nCols)
	case taskLFV:
		b := t.a
		return p.bandTiles[b] == p.tileCols && (b+1 >= nb || p.bandTiles[b+1] == p.tileCols)
	case taskLFH:
		b, pl := t.a, t.b
		return p.lfv[b*3+pl] && (b == 0 || p.lfv[(b-1)*3+pl])
	case taskCdefDir:
		b := t.a
		return p.lfh[b*3] && (b+1 >= nb || p.lfh[(b+1)*3])
	case taskCdef:
		b, pl := t.a, t.b
		return p.cdefDir[b] && p.lfh[b*3+pl] && (b+1 >= nb || p.lfh[(b+1)*3+pl])
	default: // taskLR
		s, pl := t.a, t.b
		return (s == 0 || p.cdef[(s-1)*3+pl]) && (s >= nb || p.cdef[s*3+pl])
	}
}

// next takes the first ready task (p.mu held); it waits while none is
// ready and returns nil when all tasks are taken or on abort.
func (p *pipeState) next() *pipeTask {
	for {
		if p.abort.Load() {
			return nil
		}
		for p.first < len(p.tasks) && p.tasks[p.first].taken {
			p.first++
		}
		if p.first == len(p.tasks) {
			return nil
		}
		for k := p.first; k < len(p.tasks); k++ {
			t := &p.tasks[k]
			if !t.taken && p.ready(t) {
				t.taken = true
				p.running++
				return t
			}
		}
		if p.running == 0 {
			// Nothing runs and nothing is ready: cannot happen with a
			// consistent task list; fail rather than hang.
			p.abort.Store(true)
			return nil
		}
		p.sched.Wait()
	}
}

// reconDone records that tile i finished superblock row r (p.mu held).
func (p *pipeState) reconDone(i, r, sbSize4 int) {
	if p.post == nil {
		return
	}
	pt := &p.tiles[i]
	lo := pt.miRowStart + r*sbSize4
	hi := min(lo+sbSize4, pt.miRowEnd)
	for b := lo / 16; b <= (hi-1)/16 && b < len(p.bandTiles); b++ {
		p.bandTiles[b]++
	}
}

// usePipeline reports whether the tiles of the current frame are decoded
// in two stages.
func (d *decoder) usePipeline() bool {
	return d.threads > 1 && d.vs != nil && !d.fh.allow_intrabc
}

// decodeTilesPipelined decodes the tiles of jobs on up to d.threads
// goroutines with the parse / reconstruct split described above; when
// jobs are all tiles of the frame, the post filters are pipelined behind
// reconstruction too (d.postRows is then set).
func (d *decoder) decodeTilesPipelined(jobs []tileJob) error {
	f := &d.fh
	sbSize4 := 16
	if d.seq.use_128x128_superblock {
		sbSize4 = 32
	}
	if d.pipe == nil {
		d.pipe = &pipeState{}
		d.pipe.sched.L = &d.pipe.mu
	}
	p := d.pipe
	p.abort.Store(false)
	p.tiles = p.tiles[:0]
	nRowsTotal := 0
	for _, j := range jobs {
		tr, tc := j.num/f.TileCols, j.num%f.TileCols
		pt := pipeTile{job: j, tileRow: tr, tileCol: tc,
			miRowStart: f.MiRowStarts[tr], miRowEnd: f.MiRowStarts[tr+1],
			miColStart: f.MiColStarts[tc], miColEnd: f.MiColStarts[tc+1]}
		pt.nRows = (pt.miRowEnd - pt.miRowStart + sbSize4 - 1) / sbSize4
		pt.nCols = (pt.miColEnd - pt.miColStart + sbSize4 - 1) / sbSize4
		pt.rowBase = nRowsTotal
		nRowsTotal += pt.nRows
		p.tiles = append(p.tiles, pt)
	}
	for len(p.rows) < nRowsTotal {
		p.rows = append(p.rows, &sbRow{})
	}
	for _, r := range p.rows[:nRowsTotal] {
		r.parsed, r.recon = 0, 0
		r.pubBlocks, r.pubCoefs, r.pubPal = nil, nil, nil
		r.cond.L = &p.mu
	}

	// Post filters in the pipeline: only when this group holds every tile
	// (the filters read across tile boundaries) and without superres.
	p.post = nil
	d.postRows = nil
	nb := 0
	if len(jobs) == f.TileCols*f.TileRows && !f.use_superres {
		if rows, err := post.NewRows(d.postFrame(), d.threads); err == nil {
			p.post = rows
			nb = rows.NumBands
		}
	}
	p.tileCols = f.TileCols
	p.bandTiles = reuse(p.bandTiles, nb)
	p.lfv = reuse(p.lfv, 3*nb)
	p.lfh = reuse(p.lfh, 3*nb)
	p.cdef = reuse(p.cdef, 3*nb)
	p.cdefDir = reuse(p.cdefDir, nb)

	p.tasks = p.tasks[:0]
	p.first, p.running = 0, 0
	for i := range p.tiles {
		p.tasks = append(p.tasks, pipeTask{kind: taskParse, a: i})
	}
	nParse := len(p.tasks)
	for i, pt := range p.tiles {
		for r := 0; r < pt.nRows; r++ {
			p.tasks = append(p.tasks, pipeTask{kind: taskRecon, a: i, b: r, miRow: pt.miRowStart + r*sbSize4})
		}
	}
	slices.SortStableFunc(p.tasks[nParse:], func(a, b pipeTask) int {
		if a.miRow != b.miRow {
			return a.miRow - b.miRow
		}
		return a.a - b.a
	})
	if p.post != nil {
		// Interleave the post filter tasks after the reconstruction of
		// the rows they need (priority order only; readiness is checked).
		recon := append([]pipeTask(nil), p.tasks[nParse:]...)
		p.tasks = p.tasks[:nParse]
		nLR := p.post.NumStripes
		np := p.post.NumPlanes()
		nextV, nextC, nextR := 0, 0, 0
		emit := func(hb int) {
			for ; nextV < nb && nextV+1 <= hb; nextV++ {
				for pl := 0; pl < np; pl++ {
					p.tasks = append(p.tasks, pipeTask{kind: taskLFV, a: nextV, b: pl})
				}
				for pl := 0; pl < np; pl++ {
					p.tasks = append(p.tasks, pipeTask{kind: taskLFH, a: nextV, b: pl})
				}
			}
			for ; nextC < nb && (nextC+2 <= nextV || nextV == nb); nextC++ {
				p.tasks = append(p.tasks, pipeTask{kind: taskCdefDir, a: nextC})
				for pl := 0; pl < np; pl++ {
					p.tasks = append(p.tasks, pipeTask{kind: taskCdef, a: nextC, b: pl})
				}
			}
			for ; nextR < nLR && (nextR+1 <= nextC || nextC == nb); nextR++ {
				for pl := 0; pl < np; pl++ {
					p.tasks = append(p.tasks, pipeTask{kind: taskLR, a: nextR, b: pl})
				}
			}
		}
		for k := 0; k < len(recon); {
			m := recon[k].miRow
			for ; k < len(recon) && recon[k].miRow == m; k++ {
				p.tasks = append(p.tasks, recon[k])
			}
			emit((m + sbSize4 - 1) / 16)
		}
		emit(nb)
	}

	n := min(d.threads, len(p.tasks))
	for len(d.workers) < n {
		d.workers = append(d.workers, &decoder{})
	}
	var mu sync.Mutex
	var firstErr error
	var saved *cdfContext
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		w := d.workers[i]
		wt, wib := w.tile, w.interBuf
		*w = *d
		w.tile, w.interBuf = wt, wib
		w.workers = nil
		w.abort = &p.abort
		w.savedCdf = nil
		w.pipe = p
		w.allocTileContexts()
		wg.Add(1)
		go func(wi int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					de, ok := r.(decodeError)
					err := de.err
					if !ok {
						err = errFormat("internal error: %v", r)
					}
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					p.stop()
				}
			}()
			p.mu.Lock()
			for {
				task := p.next()
				if task == nil {
					break
				}
				p.mu.Unlock()
				w.runTask(wi, task, sbSize4)
				if w.savedCdf != nil {
					mu.Lock()
					saved = w.savedCdf
					mu.Unlock()
					w.savedCdf = nil
				}
				p.mu.Lock()
				p.running--
				switch task.kind {
				case taskLFV:
					p.lfv[task.a*3+task.b] = true
				case taskLFH:
					p.lfh[task.a*3+task.b] = true
				case taskCdefDir:
					p.cdefDir[task.a] = true
				case taskCdef:
					p.cdef[task.a*3+task.b] = true
				}
				p.sched.Broadcast()
			}
			p.mu.Unlock()
		}(i)
	}
	wg.Wait()
	for _, w := range d.workers[:n] {
		w.frame, w.vs, w.seq, w.abort, w.pipe = nil, nil, nil, nil, nil
		w.mode = modeBoth
		w.prow = nil
	}
	if firstErr == nil && p.abort.Load() {
		firstErr = errFormat("internal error: pipeline stalled")
	}
	if firstErr != nil {
		p.post = nil
		return firstErr
	}
	if saved != nil {
		d.savedCdf = saved
	}
	if p.post != nil {
		if d.opt.Stop != nil && d.opt.Stop() {
			p.post = nil
			return common.ErrStopped
		}
		d.postRows = p.post
		p.post = nil
	}
	return nil
}

// runTask runs one pipeline task on worker wi.
func (d *decoder) runTask(wi int, t *pipeTask, sbSize4 int) {
	p := d.pipe
	switch t.kind {
	case taskParse:
		d.parseTile(t.a)
	case taskRecon:
		d.reconRow(t.a, t.b)
	case taskLFV:
		p.post.LoopFilterV(t.a, t.b)
	case taskLFH:
		p.post.LoopFilterH(t.a, t.b)
	case taskCdefDir:
		p.post.CdefDirections(wi, t.a)
	case taskCdef:
		p.post.Cdef(wi, t.a, t.b)
	default:
		p.post.Restore(wi, t.a, t.b)
	}
}

// parseTile runs the parse stage of pipe tile i.
func (d *decoder) parseTile(i int) {
	pt := &d.pipe.tiles[i]
	d.mode = modeParse
	d.ptile = i
	d.decodeOneTile(pt.job)
	d.mode = modeBoth
	d.prow = nil
}

// beginParseRow starts recording superblock row r of the current tile.
func (d *decoder) beginParseRow(r int) {
	p := d.pipe
	pt := &p.tiles[d.ptile]
	row := p.rows[pt.rowBase+r]
	row.blocks = row.blocks[:0]
	row.coefs = row.coefs[:0]
	row.pal = row.pal[:0]
	if cap(row.sbEnd) < pt.nCols {
		row.sbEnd = make([]int32, pt.nCols)
	}
	row.sbEnd = row.sbEnd[:pt.nCols]
	d.prow = row
}

// endParseSB publishes superblock c of the current row.
func (d *decoder) endParseSB(c int) {
	p := d.pipe
	row := d.prow
	row.sbEnd[c] = int32(len(row.blocks))
	p.mu.Lock()
	row.parsed = c + 1
	row.pubBlocks, row.pubCoefs, row.pubPal = row.blocks, row.coefs, row.pal
	row.cond.Broadcast()
	if c == 0 {
		p.sched.Broadcast() // the row's reconstruction can start
	}
	p.mu.Unlock()
}

// reconRow reconstructs superblock row r of pipe tile i.
func (d *decoder) reconRow(i, r int) {
	p := d.pipe
	pt := &p.tiles[i]
	t := &d.tile
	sbSize := BLOCK_64X64
	if d.seq.use_128x128_superblock {
		sbSize = BLOCK_128X128
	}
	sbSize4 := Num_4x4_Blocks_Wide[sbSize]
	t.MiRowStart, t.MiRowEnd = pt.miRowStart, pt.miRowEnd
	t.MiColStart, t.MiColEnd = pt.miColStart, pt.miColEnd
	row := p.rows[pt.rowBase+r]
	var above *sbRow
	if r > 0 {
		above = p.rows[pt.rowBase+r-1]
	}
	d.mode = modeRecon
	defer func() { d.mode = modeBoth }()
	miRow := pt.miRowStart + r*sbSize4
	bi, ci, pi := 0, 0, 0
	for c := 0; c < pt.nCols; c++ {
		blocks, coefs, pal := p.waitParsed(d, row, c+1)
		if above != nil {
			p.waitRecon(d, above, min(c+2, pt.nCols))
		}
		if d.opt.Stop != nil && d.opt.Stop() {
			d.fail(common.ErrStopped)
		}
		d.clearBlockDecodedFlags(miRow, pt.miColStart+c*sbSize4, sbSize4)
		d.rcoefs, d.rpos = coefs, ci
		end := int(row.sbEnd[c])
		for ; bi < end; bi++ {
			pi = d.restoreBlock(&blocks[bi], pal, pi)
			d.computePrediction()
			d.residual()
		}
		ci = d.rpos
		d.rcoefs = nil
		p.mu.Lock()
		row.recon = c + 1
		row.cond.Broadcast()
		if c+1 == min(2, pt.nCols) {
			p.sched.Broadcast() // the row below can start
		}
		if c+1 == pt.nCols {
			p.reconDone(i, r, sbSize4)
		}
		p.mu.Unlock()
	}
}

// saveBlock records the current block (parse stage).
func (d *decoder) saveBlock() {
	t := &d.tile
	row := d.prow
	var fl uint16
	set := func(b bool, bit uint16) {
		if b {
			fl |= bit
		}
	}
	set(t.HasChroma, bfHasChroma)
	set(t.AvailU, bfAvailU)
	set(t.AvailL, bfAvailL)
	set(t.AvailUChroma, bfAvailUChroma)
	set(t.AvailLChroma, bfAvailLChroma)
	set(t.skip, bfSkip)
	set(t.Lossless, bfLossless)
	set(t.is_inter, bfIsInter)
	set(t.use_filter_intra, bfFilterIntra)
	set(t.wedge_interintra, bfWedgeInterIntra)
	set(t.LocalValid, bfLocalValid)
	set(t.interintra, bfInterIntra)
	b := blockRec{
		miRow: int32(t.MiRow), miCol: int32(t.MiCol),
		miSize: uint8(t.MiSize), txSize: uint8(t.TxSize),
		yMode: uint8(t.YMode), uvMode: uint8(t.UVMode),
		segmentID: uint8(t.segment_id), qIndex: uint8(t.CurrentQIndex),
		angleY: int8(t.AngleDeltaY), angleUV: int8(t.AngleDeltaUV),
		cflU: int8(t.CflAlphaU), cflV: int8(t.CflAlphaV),
		filterIntraMode: uint8(t.filter_intra_mode),
		palY:            uint8(t.PaletteSizeY), palUV: uint8(t.PaletteSizeUV),
		interintraMode: uint8(t.interintra_mode), motionMode: uint8(t.motion_mode),
		compoundType: uint8(t.compound_type),
		wedgeIndex:   uint8(t.wedge_index), wedgeSign: uint8(t.wedge_sign), maskType: uint8(t.mask_type),
		refFrame: [2]int8{int8(t.RefFrame[0]), int8(t.RefFrame[1])},
	}
	if t.is_inter && t.motion_mode == LOCALWARP {
		for k, v := range t.LocalWarpParams {
			b.warp[k] = int32(v)
		}
	}
	if !t.is_inter && (t.PaletteSizeY > 0 || t.PaletteSizeUV > 0) {
		fl |= bfPalette
		row.pal = append(row.pal, t.palette_colors_y[:]...)
		row.pal = append(row.pal, t.palette_colors_u[:]...)
		row.pal = append(row.pal, t.palette_colors_v[:]...)
		bw, bh := Block_Width[t.MiSize], Block_Height[t.MiSize]
		if t.PaletteSizeY > 0 {
			for y := 0; y < bh; y++ {
				for _, v := range t.ColorMapY[y*64 : y*64+bw] {
					row.pal = append(row.pal, uint16(v))
				}
			}
		}
		if t.PaletteSizeUV > 0 {
			cw, ch := d.uvColorMapSize(bw, bh)
			for y := 0; y < ch; y++ {
				for _, v := range t.ColorMapUV[y*64 : y*64+cw] {
					row.pal = append(row.pal, uint16(v))
				}
			}
		}
	}
	b.flags = fl
	row.blocks = append(row.blocks, b)
}

// uvColorMapSize returns the size of ColorMapUV for a bw x bh block
// (palette_tokens(): at least 4 x 4).
func (d *decoder) uvColorMapSize(bw, bh int) (int, int) {
	cw, ch := bw>>uint(d.seq.subsampling_x), bh>>uint(d.seq.subsampling_y)
	if cw < 4 {
		cw += 2
	}
	if ch < 4 {
		ch += 2
	}
	return cw, ch
}

// restoreBlock loads a recorded block into the tile state (reconstruction
// stage); pi is the position in pal, the new one is returned.
func (d *decoder) restoreBlock(b *blockRec, pal []uint16, pi int) int {
	t := &d.tile
	fl := b.flags
	t.MiRow, t.MiCol, t.MiSize = int(b.miRow), int(b.miCol), int(b.miSize)
	t.bw4, t.bh4 = Num_4x4_Blocks_Wide[t.MiSize], Num_4x4_Blocks_High[t.MiSize]
	t.HasChroma = fl&bfHasChroma != 0
	t.AvailU = fl&bfAvailU != 0
	t.AvailL = fl&bfAvailL != 0
	t.AvailUChroma = fl&bfAvailUChroma != 0
	t.AvailLChroma = fl&bfAvailLChroma != 0
	t.skip = fl&bfSkip != 0
	t.Lossless = fl&bfLossless != 0
	t.is_inter = fl&bfIsInter != 0
	t.use_intrabc = false
	t.use_filter_intra = fl&bfFilterIntra != 0
	t.wedge_interintra = fl&bfWedgeInterIntra != 0
	t.LocalValid = fl&bfLocalValid != 0
	t.interintra = fl&bfInterIntra != 0
	t.TxSize = int(b.txSize)
	t.YMode, t.UVMode = int(b.yMode), int(b.uvMode)
	t.segment_id, t.CurrentQIndex = int(b.segmentID), int(b.qIndex)
	t.AngleDeltaY, t.AngleDeltaUV = int(b.angleY), int(b.angleUV)
	t.CflAlphaU, t.CflAlphaV = int(b.cflU), int(b.cflV)
	t.filter_intra_mode = int(b.filterIntraMode)
	t.PaletteSizeY, t.PaletteSizeUV = int(b.palY), int(b.palUV)
	t.interintra_mode, t.motion_mode = int(b.interintraMode), int(b.motionMode)
	t.compound_type = int(b.compoundType)
	t.wedge_index, t.wedge_sign, t.mask_type = int(b.wedgeIndex), int(b.wedgeSign), int(b.maskType)
	t.RefFrame = [2]int{int(b.refFrame[0]), int(b.refFrame[1])}
	if t.is_inter && t.motion_mode == LOCALWARP {
		for k, v := range b.warp {
			t.LocalWarpParams[k] = int(v)
		}
	}
	if fl&bfPalette != 0 {
		if pi+3*PALETTE_COLORS > len(pal) {
			d.fail(errFormat("internal error: palette records"))
		}
		copy(t.palette_colors_y[:], pal[pi:])
		copy(t.palette_colors_u[:], pal[pi+PALETTE_COLORS:])
		copy(t.palette_colors_v[:], pal[pi+2*PALETTE_COLORS:])
		pi += 3 * PALETTE_COLORS
		bw, bh := Block_Width[t.MiSize], Block_Height[t.MiSize]
		cp := func(m []uint8, w, h int) {
			if w > 64 || h > 64 || pi+w*h > len(pal) {
				d.fail(errFormat("internal error: palette records"))
			}
			for y := 0; y < h; y++ {
				for x, v := range pal[pi : pi+w] {
					m[y*64+x] = uint8(v)
				}
				pi += w
			}
		}
		if t.PaletteSizeY > 0 {
			cp(t.ColorMapY[:], bw, bh)
		}
		if t.PaletteSizeUV > 0 {
			cw, ch := d.uvColorMapSize(bw, bh)
			cp(t.ColorMapUV[:], cw, ch)
		}
	}
	return pi
}

// pushCoefs records the coefficients coeffs() left in t.Quant (parse
// stage) and clears them.
func (d *decoder) pushCoefs(eob, txSz int) {
	t := &d.tile
	row := d.prow
	if eob == 0 {
		row.coefs = append(row.coefs, 0)
		return
	}
	hi := len(row.coefs)
	row.coefs = append(row.coefs, 0)
	scan := getScan(txSz, t.planeTxType)
	q := t.Quant[:]
	n := 0
	for _, pos := range scan[:eob] {
		if v := q[pos]; v != 0 {
			row.coefs = append(row.coefs, v<<10|int32(pos))
			q[pos] = 0
			n++
		}
	}
	row.coefs[hi] = int32(eob) | int32(t.planeTxType)<<11 | int32(n)<<15
}

// popCoefs loads the next recorded coefficients into t.Quant
// (reconstruction stage) and returns eob.
func (d *decoder) popCoefs() int {
	t := &d.tile
	c := d.rcoefs
	if d.rpos >= len(c) {
		d.fail(errFormat("internal error: coefficient records"))
	}
	h := c[d.rpos]
	d.rpos++
	eob := int(h & 0x7FF)
	n := int(h >> 15)
	if eob == 0 {
		return 0
	}
	if d.rpos+n > len(c) {
		d.fail(errFormat("internal error: coefficient records"))
	}
	t.planeTxType = int(h>>11) & 15
	t.nzRows, t.nzCols = 32, 32
	q := t.Quant[:]
	for _, v := range c[d.rpos : d.rpos+n] {
		q[v&1023] = v >> 10
	}
	d.rpos += n
	return eob
}

// parallelFor runs fn(i) for i in [0, n) on up to threads goroutines
// (inline when threads <= 1). A panic in fn is re-raised on the caller.
func parallelFor(threads, n int, fn func(i int)) {
	k := min(threads, n)
	if k <= 1 {
		for i := 0; i < n; i++ {
			fn(i)
		}
		return
	}
	var next atomic.Int32
	var wg sync.WaitGroup
	var mu sync.Mutex
	var perr any
	for w := 0; w < k; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					mu.Lock()
					if perr == nil {
						perr = r
					}
					mu.Unlock()
					next.Store(int32(n))
				}
			}()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
	if perr != nil {
		panic(perr)
	}
}
