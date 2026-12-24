package textgrid

import (
	"image"
	"image/color"
	"math"
)

// Inline images (Options.Images): the pictures the page draws, as cell
// rectangles over blank cells, with their pixels scaled to the
// terminal's cell size (Options.ImagePixels) for a graphics protocol
// (sixel, kitty, iTerm2: package tui).

// Image is a picture over a rectangle of blank cells.
type Image struct {
	Rect Rect
	// Pix holds the picture of Rect at the requested cell size
	// (Rect.C1-C0 x CellW wide, ...), possibly smaller when the picture
	// was too large (see the limits). nil: no pixels (Options.ImagePixels
	// off, or over the budget of one render).
	Pix *image.RGBA
	// ID identifies the pixels across renders: the same source, part and
	// size give the same ID with the same Options.Cache (0: no cache).
	ID uint64
}

// Limits on images (hostile documents, memory).
const (
	maxImages      = 256       // images in one grid
	maxImagePixels = 1 << 20   // pixels of one scaled image (larger: scaled down)
	maxRenderPix   = 8 << 20   // scaled pixels made by one render
	maxCacheBytes  = 128 << 20 // ImageCache size before it is emptied
	minImageCells  = 2         // smaller pictures (icons) are left out
	maxSamples     = 4         // source samples per axis for one pixel
)

// ImageCache keeps scaled image pixels between renders of a page. It is
// not safe for concurrent use: use it on the rendering goroutine only.
type ImageCache struct {
	m      map[imageKey]cached
	bytes  int
	nextID uint64
}

type imageKey struct {
	src                any   // the source image (a pointer: see srcKey)
	tw, th             int   // scaled size
	fx0, fy0, fx1, fy1 int32 // source rectangle in 1/64 px
}

type cached struct {
	pix *image.RGBA
	id  uint64
}

// NewImageCache returns an empty cache.
func NewImageCache() *ImageCache { return &ImageCache{m: map[imageKey]cached{}} }

// srcKey returns a comparable identity for img (nil when it has none that
// is safe to use as a map key).
func srcKey(img image.Image) any {
	switch v := img.(type) {
	case *image.RGBA, *image.NRGBA, *image.YCbCr, *image.Paletted, *image.Gray, *image.Gray16,
		*image.RGBA64, *image.NRGBA64, *image.CMYK, *image.Alpha, *image.NYCbCrA, *image.Uniform:
		return v
	}
	return nil
}

// images collects the image placements (renderer.p.images, in paint
// order) into g.Images.
func (r *renderer) images() {
	g := r.g
	budget := maxRenderPix
	cw, ch := r.opts.ImageCellW, r.opts.ImageCellH
	if cw <= 0 || ch <= 0 || cw > 64 || ch > 128 {
		cw, ch = int(CellW), int(CellH)
	}
	ims := r.p.images
	for k := len(ims) - 1; k >= 0 && len(g.Images) < maxImages; k-- {
		ir := ims[k]
		c := g.clip(cellRect(ir.r))
		if c.Empty() || (c.C1-c.C0)*(c.R1-c.R0) < minImageCells || ir.dst.W() <= 0 || ir.dst.H() <= 0 {
			continue
		}
		if !r.blank(c) || overlaps(g.Images, c) {
			continue // text wins over pictures; the top-most picture wins
		}
		im := Image{Rect: c}
		if r.opts.ImagePixels {
			tw, th := (c.C1-c.C0)*cw, (c.R1-c.R0)*ch
			if tw*th > maxImagePixels {
				f := math.Sqrt(float64(maxImagePixels) / float64(tw*th))
				tw, th = max(1, int(float64(tw)*f)), max(1, int(float64(th)*f))
			}
			if tw*th <= budget {
				// the part of the source under the cells
				px := func(x, y float64) (float64, float64) {
					return ir.src.Min.X + (x-ir.dst.Min.X)*ir.src.W()/ir.dst.W(),
						ir.src.Min.Y + (y-ir.dst.Min.Y)*ir.src.H()/ir.dst.H()
				}
				x0, y0 := px(float64(c.C0)*CellW, float64(c.R0)*CellH)
				x1, y1 := px(float64(c.C1)*CellW, float64(c.R1)*CellH)
				im.Pix, im.ID = r.scaled(ir.img, x0, y0, x1, y1, tw, th)
				if im.Pix != nil {
					budget -= tw * th
				}
			}
		}
		g.Images = append(g.Images, im)
	}
}

// blank reports whether no cell of c holds a character or a border.
func (r *renderer) blank(c Rect) bool {
	g := r.g
	for row := c.R0; row < c.R1; row++ {
		for _, cell := range g.Cells[row*g.Cols+c.C0 : row*g.Cols+c.C1] {
			if cell.R != 0 || cell.Line != 0 {
				return false
			}
		}
	}
	return true
}

func overlaps(ims []Image, c Rect) bool {
	for _, im := range ims {
		if im.Rect.C0 < c.C1 && c.C0 < im.Rect.C1 && im.Rect.R0 < c.R1 && c.R0 < im.Rect.R1 {
			return true
		}
	}
	return false
}

// scaled returns the source rectangle (x0, y0)-(x1, y1) of src (pixels,
// fractional) scaled to tw x th, from the cache when possible.
func (r *renderer) scaled(src image.Image, x0, y0, x1, y1 float64, tw, th int) (*image.RGBA, uint64) {
	b := src.Bounds()
	if b.Empty() || b.Dx() > 1<<15 || b.Dy() > 1<<15 || !(x1 > x0) || !(y1 > y0) {
		return nil, 0
	}
	x0, x1 = math.Max(x0, float64(b.Min.X)), math.Min(x1, float64(b.Max.X))
	y0, y1 = math.Max(y0, float64(b.Min.Y)), math.Min(y1, float64(b.Max.Y))
	if !(x1 > x0) || !(y1 > y0) {
		return nil, 0
	}
	cache := r.opts.Cache
	var key imageKey
	if k := srcKey(src); k != nil && cache != nil {
		q := func(v float64) int32 { return int32(math.Round(v * 64)) }
		key = imageKey{src: k, tw: tw, th: th, fx0: q(x0), fy0: q(y0), fx1: q(x1), fy1: q(y1)}
		if c, ok := cache.m[key]; ok {
			return c.pix, c.id
		}
	}
	pix := scale(src, x0, y0, x1, y1, tw, th)
	if key.src == nil {
		return pix, 0
	}
	if cache.m == nil {
		cache.m = map[imageKey]cached{}
	}
	if cache.bytes+len(pix.Pix) > maxCacheBytes {
		clear(cache.m)
		cache.bytes = 0
	}
	cache.nextID++
	cache.m[key] = cached{pix: pix, id: cache.nextID}
	cache.bytes += len(pix.Pix)
	return pix, cache.nextID
}

// scale resamples the source rectangle to tw x th (an area average of at
// most maxSamples x maxSamples source pixels per pixel), premultiplied.
func scale(src image.Image, x0, y0, x1, y1 float64, tw, th int) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	at := pixelFunc(src)
	sx, sy := (x1-x0)/float64(tw), (y1-y0)/float64(th)
	nx, ny := clampInt(int(math.Ceil(sx)), 1, maxSamples), clampInt(int(math.Ceil(sy)), 1, maxSamples)
	b := src.Bounds()
	for y := 0; y < th; y++ {
		for x := 0; x < tw; x++ {
			var r, g, bl, a, n uint32
			for j := 0; j < ny; j++ {
				py := int(y0 + (float64(y)+(float64(j)+0.5)/float64(ny))*sy)
				py = clampInt(py, b.Min.Y, b.Max.Y-1)
				for i := 0; i < nx; i++ {
					px := int(x0 + (float64(x)+(float64(i)+0.5)/float64(nx))*sx)
					px = clampInt(px, b.Min.X, b.Max.X-1)
					c := at(px, py)
					r, g, bl, a = r+uint32(c.R), g+uint32(c.G), bl+uint32(c.B), a+uint32(c.A)
					n++
				}
			}
			o := y*dst.Stride + x*4
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = uint8(r/n), uint8(g/n), uint8(bl/n), uint8(a/n)
		}
	}
	return dst
}

// pixelFunc returns a fast premultiplied pixel reader for the common
// decoded image types.
func pixelFunc(src image.Image) func(x, y int) color.RGBA {
	switch m := src.(type) {
	case *image.RGBA:
		return func(x, y int) color.RGBA {
			o := m.PixOffset(x, y)
			return color.RGBA{m.Pix[o], m.Pix[o+1], m.Pix[o+2], m.Pix[o+3]}
		}
	case *image.NRGBA:
		return func(x, y int) color.RGBA {
			o := m.PixOffset(x, y)
			a := uint32(m.Pix[o+3])
			return color.RGBA{uint8(uint32(m.Pix[o]) * a / 255), uint8(uint32(m.Pix[o+1]) * a / 255), uint8(uint32(m.Pix[o+2]) * a / 255), uint8(a)}
		}
	case *image.YCbCr:
		return func(x, y int) color.RGBA {
			yi, ci := m.YOffset(x, y), m.COffset(x, y)
			r, g, b := color.YCbCrToRGB(m.Y[yi], m.Cb[ci], m.Cr[ci])
			return color.RGBA{r, g, b, 255}
		}
	case *image.Gray:
		return func(x, y int) color.RGBA {
			v := m.Pix[m.PixOffset(x, y)]
			return color.RGBA{v, v, v, 255}
		}
	}
	return func(x, y int) color.RGBA {
		r, g, b, a := src.At(x, y).RGBA()
		return color.RGBA{uint8(r >> 8), uint8(g >> 8), uint8(b >> 8), uint8(a >> 8)}
	}
}
