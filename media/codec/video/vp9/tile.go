// Derived from libvpx, BSD-3-Clause; see THIRD_PARTY_NOTICES.md.

package vp9

import "browser/media/codec/video"

// blockCtx carries the per-block parsing context (libvpx MACROBLOCKD
// fields used while reading mode info).
type blockCtx struct {
	b                *blockInfo
	above, left      *blockInfo // nil when unavailable
	miRow, miCol     int
	bw, bh           int // block size in MI units (1 for sub8x8)
	xMis, yMis       int
	toLeft, toRight  int // mb_to_*_edge in 1/8 pel
	toTop, toBottom  int
	bmodeWl, bmodeHl int // log2 4x4 blocks per sub8x8 prediction unit
}

// parseRow decodes the entropy data of superblock row sbRow of the tile
// column. It runs strictly in row order for a tile column.
func (t *tileState) parseRow(sbRow int) error {
	fs := t.fs
	miRow := sbRow * miBlockSize
	tr := 0
	for tr+1 < fs.tileRows && miRow >= fs.rowStart[tr+1] {
		tr++
	}
	if t.tileRow != tr {
		t.tileRow = tr
		if !t.bd.init(fs.tileData[tr][t.col]) {
			return video.Corruptf("vp9: tile marker bit set")
		}
	}
	t.leftNz = [3][16]uint8{}
	t.leftPart = [8]uint8{}
	row := &t.ring[sbRow%len(t.ring)]
	nsb := (t.colEnd - t.colStart + 7) >> 3
	if len(row.sbs) < nsb {
		row.sbs = append(row.sbs, make([]sbData, nsb-len(row.sbs))...)
	}
	prog := &fs.parseProg[t.col*fs.sbRows+sbRow]
	n := int32(0)
	for miCol := t.colStart; miCol < t.colEnd; miCol += miBlockSize {
		if fs.abort.Load() {
			return errAbort
		}
		sb := &row.sbs[n]
		sb.blocks = sb.blocks[:0]
		sb.coefs = sb.coefs[:0]
		if err := t.decodePartition(sb, miRow, miCol, block64x64, 4); err != nil {
			return err
		}
		if t.bd.hasError() {
			return video.Corruptf("vp9: failed to decode tile data")
		}
		n++
		fs.publish(prog, n)
	}
	if sbRow == fs.sbRows-1 && t.col == fs.tileCols-1 {
		end := 0
		if tr == fs.tileRows-1 {
			end = t.bd.findEnd()
		} else {
			// Trailing empty tile rows: the frame ends where the last
			// (empty) tile's decoder stands after its marker bit.
			var bd boolDecoder
			bd.init(fs.tileData[fs.tileRows-1][t.col])
			end = bd.findEnd()
		}
		fs.endPos = fs.tileOff[fs.tileRows-1][t.col] + end
	}
	return nil
}

func (b *boolDecoder) findEnd() int {
	c, p := b.count, b.pos
	for c > 8 && c < 64 {
		c -= 8
		p--
	}
	if p < 0 {
		p = 0
	}
	return p
}

func (t *tileState) decodePartition(row *sbData, miRow, miCol int, bsize uint8, n4x4l2 int) error {
	fs := t.fs
	if miRow >= fs.miRows || miCol >= fs.miCols {
		return nil
	}
	n8x8l2 := n4x4l2 - 1
	num8x8 := 1 << uint(n8x8l2)
	hbs := num8x8 >> 1
	hasRows := (miRow + hbs) < fs.miRows
	hasCols := (miCol + hbs) < fs.miCols

	// read_partition
	above := int(fs.abovePart[miCol]>>uint(n8x8l2)) & 1
	left := int(t.leftPart[miRow&7]>>uint(n8x8l2)) & 1
	ctx := left*2 + above + n8x8l2*4
	var probs *[3]uint8
	if fs.h.isIntra() {
		probs = &kfPartitionProbs[ctx]
	} else {
		probs = &fs.fc.partition[ctx]
	}
	var p int
	switch {
	case hasRows && hasCols:
		p = t.bd.readTree(partitionTree[:], probs[:])
	case !hasRows && hasCols:
		if t.bd.read(int(probs[1])) != 0 {
			p = partitionSplit
		} else {
			p = partitionHorz
		}
	case hasRows && !hasCols:
		if t.bd.read(int(probs[2])) != 0 {
			p = partitionSplit
		} else {
			p = partitionVert
		}
	default:
		p = partitionSplit
	}
	if fs.counting {
		t.counts.partition[ctx][p]++
	}

	subsize := subsizeLookup[p][bsize]
	var err error
	if hbs == 0 {
		// 8x8 block split into sub8x8 prediction units.
		wl, hl := 1, 1
		if p&partitionVert != 0 {
			wl = 0
		}
		if p&partitionHorz != 0 {
			hl = 0
		}
		err = t.decodeBlock(row, miRow, miCol, subsize, 1, 1, wl, hl)
	} else {
		switch p {
		case partitionNone:
			err = t.decodeBlock(row, miRow, miCol, subsize, n4x4l2, n4x4l2, 1, 1)
		case partitionHorz:
			err = t.decodeBlock(row, miRow, miCol, subsize, n4x4l2, n8x8l2, 1, 1)
			if err == nil && hasRows {
				err = t.decodeBlock(row, miRow+hbs, miCol, subsize, n4x4l2, n8x8l2, 1, 1)
			}
		case partitionVert:
			err = t.decodeBlock(row, miRow, miCol, subsize, n8x8l2, n4x4l2, 1, 1)
			if err == nil && hasCols {
				err = t.decodeBlock(row, miRow, miCol+hbs, subsize, n8x8l2, n4x4l2, 1, 1)
			}
		default:
			if err = t.decodePartition(row, miRow, miCol, subsize, n8x8l2); err != nil {
				return err
			}
			if err = t.decodePartition(row, miRow, miCol+hbs, subsize, n8x8l2); err != nil {
				return err
			}
			if err = t.decodePartition(row, miRow+hbs, miCol, subsize, n8x8l2); err != nil {
				return err
			}
			err = t.decodePartition(row, miRow+hbs, miCol+hbs, subsize, n8x8l2)
		}
	}
	if err != nil {
		return err
	}
	if bsize >= block8x8 && (bsize == block8x8 || p != partitionSplit) {
		pc := partitionContextLookup[subsize]
		for i := 0; i < num8x8; i++ {
			if miCol+i < len(fs.abovePart) {
				fs.abovePart[miCol+i] = pc[0]
			}
			t.leftPart[(miRow+i)&7] = pc[1]
		}
	}
	return nil
}

// decodeBlock parses one block: mode info and coefficients (libvpx
// decode_block / parse_block).
func (t *tileState) decodeBlock(row *sbData, miRow, miCol int, bsize uint8, bwl, bhl, wl, hl int) error {
	fs := t.fs
	h := fs.h
	if bsize == blockInvalid {
		return video.Corruptf("vp9: invalid block size")
	}
	bw := 1 << uint(bwl-1)
	bh := 1 << uint(bhl-1)
	xMis := min(bw, fs.miCols-miCol)
	yMis := min(bh, fs.miRows-miRow)
	if bsize >= block8x8 && (h.ssx != 0 || h.ssy != 0) && ssSizeLookup[bsize][h.ssx][h.ssy] == blockInvalid {
		return video.Corruptf("vp9: invalid block size for the chroma subsampling")
	}
	idx := t.next
	limit := int32(fs.miRows * t.colEnd)
	if idx >= limit || int(idx) >= len(fs.blocks) {
		return video.Corruptf("vp9: too many blocks in tile")
	}
	t.next++
	b := &fs.blocks[idx]
	*b = blockInfo{miRow: int32(miRow), miCol: int32(miCol), bsize: bsize}
	for y := 0; y < yMis; y++ {
		g := fs.grid[(miRow+y)*fs.miCols+miCol:]
		for x := 0; x < xMis; x++ {
			g[x] = idx
		}
	}
	row.blocks = append(row.blocks, idx)

	var bc blockCtx
	bc.b = b
	bc.miRow, bc.miCol = miRow, miCol
	bc.bw, bc.bh = bw, bh
	bc.xMis, bc.yMis = xMis, yMis
	bc.toTop = -(miRow * 8 * 8)
	bc.toBottom = (fs.miRows - bh - miRow) * 8 * 8
	bc.toLeft = -(miCol * 8 * 8)
	bc.toRight = (fs.miCols - bw - miCol) * 8 * 8
	bc.bmodeWl, bc.bmodeHl = wl, hl
	if miRow != 0 {
		bc.above = &fs.blocks[fs.grid[(miRow-1)*fs.miCols+miCol]]
	}
	if miCol > t.colStart {
		bc.left = &fs.blocks[fs.grid[miRow*fs.miCols+miCol-1]]
	}

	if h.isIntra() {
		t.readIntraFrameModeInfo(&bc)
	} else {
		if err := t.readInterFrameModeInfo(&bc); err != nil {
			return err
		}
		// Save the motion info for the next frame.
		mr := mvRef{refFrame: b.refFrame, mv: b.mv}
		for y := 0; y < yMis; y++ {
			m := fs.curMvs[(miRow+y)*fs.miCols+miCol:]
			for x := 0; x < xMis; x++ {
				m[x] = mr
			}
		}
	}

	// Coefficients.
	if b.skip {
		t.resetSkipContext(&bc)
		return nil
	}
	start := len(row.coefs)
	eobTotal := t.decodeTokens(&bc, row)
	if b.isInter && bsize >= block8x8 && eobTotal == 0 {
		b.skip = true // no residual: skip loop filtering of inner edges
		row.coefs = row.coefs[:start]
	}
	return nil
}

func (t *tileState) resetSkipContext(bc *blockCtx) {
	fs := t.fs
	for p := 0; p < 3; p++ {
		ssx, ssy := 0, 0
		if p > 0 {
			ssx, ssy = fs.h.ssx, fs.h.ssy
		}
		n4w := (bc.bw << 1) >> uint(ssx)
		n4h := (bc.bh << 1) >> uint(ssy)
		a := fs.aboveNz[p]
		ai := (bc.miCol * 2) >> uint(ssx)
		for i := 0; i < n4w && ai+i < len(a); i++ {
			a[ai+i] = 0
		}
		li := ((bc.miRow * 2) & 15) >> uint(ssy)
		for i := 0; i < n4h && li+i < 16; i++ {
			t.leftNz[p][li+i] = 0
		}
	}
}
