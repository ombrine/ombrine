package av1

import (
	"sort"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// paletteModeInfo implements palette_mode_info() (5.11.46).
func (d *decoder) paletteModeInfo() {
	f := &d.fh
	s := d.seq
	t := &d.tile
	fs := d.frame
	bitDepth := s.BitDepth
	bsizeCtx := Mi_Width_Log2[t.MiSize] + Mi_Height_Log2[t.MiSize] - 2
	if t.YMode == DC_PRED {
		ctx := 0
		if t.AvailU && fs.PaletteSizes[0][(t.MiRow-1)*f.MiCols+t.MiCol] > 0 {
			ctx++
		}
		if t.AvailL && fs.PaletteSizes[0][t.MiRow*f.MiCols+t.MiCol-1] > 0 {
			ctx++
		}
		if t.sd.symbol(t.cdf.PaletteYMode[bsizeCtx][ctx][:]) != 0 {
			t.PaletteSizeY = t.sd.symbol(t.cdf.PaletteYSize[bsizeCtx][:]) + 2
			d.readPaletteColors(0, t.PaletteSizeY, t.palette_colors_y[:], bitDepth)
		}
	}
	if t.HasChroma && t.UVMode == DC_PRED {
		ctx := b2i(t.PaletteSizeY > 0)
		if t.sd.symbol(t.cdf.PaletteUVMode[ctx][:]) != 0 {
			t.PaletteSizeUV = t.sd.symbol(t.cdf.PaletteUVSize[bsizeCtx][:]) + 2
			n := t.PaletteSizeUV
			d.readPaletteColors(1, n, t.palette_colors_u[:], bitDepth)
			// palette_colors_v
			if t.sd.literal(1) != 0 { // delta_encode_palette_colors_v
				minBits := bitDepth - 4
				maxVal := 1 << uint(bitDepth)
				paletteBits := minBits + t.sd.literal(2)
				t.palette_colors_v[0] = uint16(t.sd.literal(bitDepth))
				for idx := 1; idx < n; idx++ {
					delta := t.sd.literal(paletteBits)
					if delta != 0 {
						if t.sd.literal(1) != 0 {
							delta = -delta
						}
					}
					val := int(t.palette_colors_v[idx-1]) + delta
					if val < 0 {
						val += maxVal
					}
					if val >= maxVal {
						val -= maxVal
					}
					t.palette_colors_v[idx] = uint16(clip3(0, maxVal-1, val))
				}
			} else {
				for idx := 0; idx < n; idx++ {
					t.palette_colors_v[idx] = uint16(t.sd.literal(bitDepth))
				}
			}
		}
	}
}

// readPaletteColors reads palette_colors_y (plane 0) or palette_colors_u
// (plane 1) including the palette cache.
func (d *decoder) readPaletteColors(plane, n int, colors []uint16, bitDepth int) {
	t := &d.tile
	var cache [2 * PALETTE_COLORS]uint16
	cacheN := d.getPaletteCache(plane, cache[:])
	idx := 0
	for i := 0; i < cacheN && idx < n; i++ {
		if t.sd.literal(1) != 0 {
			colors[idx] = cache[i]
			idx++
		}
	}
	if idx < n {
		colors[idx] = uint16(t.sd.literal(bitDepth))
		idx++
	}
	paletteBits := 0
	if idx < n {
		minBits := bitDepth - 3
		paletteBits = minBits + t.sd.literal(2)
	}
	maxV := (1 << uint(bitDepth)) - 1
	for idx < n {
		delta := t.sd.literal(paletteBits)
		if plane == 0 {
			delta++
		}
		colors[idx] = uint16(clip3(0, maxV, int(colors[idx-1])+delta))
		rng := (1 << uint(bitDepth)) - int(colors[idx])
		if plane == 0 {
			rng--
		}
		paletteBits = min(paletteBits, ceilLog2(rng))
		idx++
	}
	sort.Slice(colors[:n], func(i, j int) bool { return colors[i] < colors[j] })
}

func ceilLog2(x int) int {
	if x < 2 {
		return 0
	}
	i := 1
	p := 2
	for p < x {
		i++
		p <<= 1
	}
	return i
}

// getPaletteCache implements get_palette_cache() (5.11.46).
func (d *decoder) getPaletteCache(plane int, cache []uint16) int {
	f := &d.fh
	t := &d.tile
	fs := d.frame
	aboveN, leftN := 0, 0
	if (t.MiRow*MI_SIZE)%64 != 0 {
		aboveN = int(fs.PaletteSizes[plane][(t.MiRow-1)*f.MiCols+t.MiCol])
	}
	if t.AvailL {
		leftN = int(fs.PaletteSizes[plane][t.MiRow*f.MiCols+t.MiCol-1])
	}
	above := &t.abovePalColors[plane][t.MiCol]
	left := &t.leftPalColors[plane][t.MiRow]
	aboveIdx, leftIdx, n := 0, 0, 0
	for aboveIdx < aboveN && leftIdx < leftN {
		aboveC := above[aboveIdx]
		leftC := left[leftIdx]
		if leftC < aboveC {
			if n == 0 || leftC != cache[n-1] {
				cache[n] = leftC
				n++
			}
			leftIdx++
		} else {
			if n == 0 || aboveC != cache[n-1] {
				cache[n] = aboveC
				n++
			}
			aboveIdx++
			if leftC == aboveC {
				leftIdx++
			}
		}
	}
	for ; aboveIdx < aboveN; aboveIdx++ {
		val := above[aboveIdx]
		if n == 0 || val != cache[n-1] {
			cache[n] = val
			n++
		}
	}
	for ; leftIdx < leftN; leftIdx++ {
		val := left[leftIdx]
		if n == 0 || val != cache[n-1] {
			cache[n] = val
			n++
		}
	}
	return n
}

// paletteTokens implements palette_tokens() (5.11.49).
func (d *decoder) paletteTokens() {
	f := &d.fh
	s := d.seq
	t := &d.tile
	blockHeight := Block_Height[t.MiSize]
	blockWidth := Block_Width[t.MiSize]
	onscreenHeight := min(blockHeight, (f.MiRows-t.MiRow)*MI_SIZE)
	onscreenWidth := min(blockWidth, (f.MiCols-t.MiCol)*MI_SIZE)
	if t.PaletteSizeY != 0 {
		d.readColorMap(t.ColorMapY[:], t.PaletteSizeY, 0, blockWidth, blockHeight, onscreenWidth, onscreenHeight)
	}
	if t.PaletteSizeUV != 0 {
		blockHeight >>= uint(s.subsampling_y)
		blockWidth >>= uint(s.subsampling_x)
		onscreenHeight >>= uint(s.subsampling_y)
		onscreenWidth >>= uint(s.subsampling_x)
		if blockWidth < 4 {
			blockWidth += 2
			onscreenWidth += 2
		}
		if blockHeight < 4 {
			blockHeight += 2
			onscreenHeight += 2
		}
		d.readColorMap(t.ColorMapUV[:], t.PaletteSizeUV, 1, blockWidth, blockHeight, onscreenWidth, onscreenHeight)
	}
}

func (d *decoder) readColorMap(m []uint8, n, plane, blockWidth, blockHeight, onscreenWidth, onscreenHeight int) {
	t := &d.tile
	const stride = 64
	m[0] = uint8(d.readNS(n))
	for i := 1; i < onscreenHeight+onscreenWidth-1; i++ {
		for j := min(i, onscreenWidth-1); j >= max(0, i-onscreenHeight+1); j-- {
			var order [PALETTE_COLORS]uint8
			hash := paletteColorContext(m, i-j, j, n, &order)
			ctx := 0
			if hash >= 0 && hash < len(Palette_Color_Context) && Palette_Color_Context[hash] >= 0 {
				ctx = Palette_Color_Context[hash]
			}
			var idx int
			if plane == 0 {
				idx = t.sd.symbol(paletteYColorCdf(&t.cdf, n, ctx))
			} else {
				idx = t.sd.symbol(paletteUVColorCdf(&t.cdf, n, ctx))
			}
			m[(i-j)*stride+j] = order[idx]
		}
	}
	for i := 0; i < onscreenHeight; i++ {
		for j := onscreenWidth; j < blockWidth; j++ {
			m[i*stride+j] = m[i*stride+onscreenWidth-1]
		}
	}
	for i := onscreenHeight; i < blockHeight; i++ {
		copy(m[i*stride:i*stride+blockWidth], m[(onscreenHeight-1)*stride:])
	}
}

// readNS reads an NS(n) value with the symbol decoder's literal bits.
func (d *decoder) readNS(n int) int {
	t := &d.tile
	w := 0
	for x := n; x != 0; x >>= 1 {
		w++
	}
	m := (1 << uint(w)) - n
	v := t.sd.literal(w - 1)
	if v < m {
		return v
	}
	extra := t.sd.literal(1)
	return (v << 1) - m + extra
}

// paletteColorContext implements get_palette_color_context() (5.11.50),
// returning ColorContextHash and filling order (ColorOrder).
func paletteColorContext(m []uint8, r, c, n int, order *[PALETTE_COLORS]uint8) int {
	const stride = 64
	var scores [PALETTE_COLORS]int
	for i := 0; i < PALETTE_COLORS; i++ {
		order[i] = uint8(i)
	}
	if c > 0 {
		scores[m[r*stride+c-1]&7] += 2
	}
	if r > 0 && c > 0 {
		scores[m[(r-1)*stride+c-1]&7]++
	}
	if r > 0 {
		scores[m[(r-1)*stride+c]&7] += 2
	}
	for i := 0; i < PALETTE_NUM_NEIGHBORS; i++ {
		maxScore := scores[i]
		maxIdx := i
		for j := i + 1; j < n; j++ {
			if scores[j] > maxScore {
				maxScore = scores[j]
				maxIdx = j
			}
		}
		if maxIdx != i {
			maxScore = scores[maxIdx]
			maxColorOrder := order[maxIdx]
			for k := maxIdx; k > i; k-- {
				scores[k] = scores[k-1]
				order[k] = order[k-1]
			}
			scores[i] = maxScore
			order[i] = maxColorOrder
		}
	}
	hash := 0
	for i := 0; i < PALETTE_NUM_NEIGHBORS; i++ {
		hash += scores[i] * Palette_Color_Hash_Multipliers[i]
	}
	return hash
}

func paletteYColorCdf(c *cdfContext, n, ctx int) []uint16 {
	switch n {
	case 2:
		return c.PaletteSize2YColor[ctx][:]
	case 3:
		return c.PaletteSize3YColor[ctx][:]
	case 4:
		return c.PaletteSize4YColor[ctx][:]
	case 5:
		return c.PaletteSize5YColor[ctx][:]
	case 6:
		return c.PaletteSize6YColor[ctx][:]
	case 7:
		return c.PaletteSize7YColor[ctx][:]
	}
	return c.PaletteSize8YColor[ctx][:]
}

func paletteUVColorCdf(c *cdfContext, n, ctx int) []uint16 {
	switch n {
	case 2:
		return c.PaletteSize2UVColor[ctx][:]
	case 3:
		return c.PaletteSize3UVColor[ctx][:]
	case 4:
		return c.PaletteSize4UVColor[ctx][:]
	case 5:
		return c.PaletteSize5UVColor[ctx][:]
	case 6:
		return c.PaletteSize6UVColor[ctx][:]
	case 7:
		return c.PaletteSize7UVColor[ctx][:]
	}
	return c.PaletteSize8UVColor[ctx][:]
}
