//go:build linux

package wayland

import (
	"errors"
	"image"

	"browser/internal/brand"
)

// Window icons through xdg-toplevel-icon-v1 (staging; KWin, among
// others). Compositors without it show the icon of the desktop entry
// named by the app_id (brand.AppID): cmd/mkicons -xdg installs the
// .desktop file and the hicolor icons (docs/releasing.md).

var (
	ifToplevelIconMgr = &iface{
		name: "xdg_toplevel_icon_manager_v1",
		events: []msgSig{
			{name: "icon_size", sig: "i"},
			{name: "done", sig: ""},
		},
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "create_icon", sig: "n"},
			{name: "set_icon", sig: "o?o"},
		},
	}
	ifToplevelIcon = &iface{
		name: "xdg_toplevel_icon_v1",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "set_name", sig: "s"},
			{name: "add_buffer", sig: "oi"},
		},
	}
)

const (
	opIconMgrCreateIcon = 1
	opIconMgrSetIcon    = 2
	opIconDestroy       = 0
	opIconSetName       = 1
	opIconAddBuffer     = 2
)

// defaultIconSizes are the sizes of the logo given to the compositor.
var defaultIconSizes = []int{16, 24, 32, 48, 64, 128}

// setIconSizes are the sizes made from an image passed to SetIcon.
var setIconSizes = []int{16, 32, 48}

// maxIconSource bounds the source image accepted by SetIcon.
const maxIconSource = 4096

var errNoIconProtocol = errors.New("wayland: compositor has no xdg_toplevel_icon_manager_v1")

// setDefaultIcon gives the toplevel the logo: the icon theme name
// brand.AppID (used when the hicolor icons are installed) with the
// embedded pixels as the fallback. It runs before the first commit.
func (w *Window) setDefaultIcon() {
	var imgs []image.Image
	for _, n := range defaultIconSizes {
		if img := brand.Icon(n); img != nil {
			imgs = append(imgs, img)
		}
	}
	w.setToplevelIcon(AppID, imgs)
}

// SetIcon sets the window icon from img, resampled to 16, 32 and 48
// pixels, on compositors with xdg-toplevel-icon-v1. It implements
// platform.Iconer.
func (w *Window) SetIcon(img image.Image) error {
	if img == nil {
		return errors.New("wayland: nil icon")
	}
	b := img.Bounds()
	if b.Empty() || b.Dx() > maxIconSource || b.Dy() > maxIconSource {
		return errors.New("wayland: bad icon size")
	}
	imgs := make([]image.Image, len(setIconSizes))
	for i, n := range setIconSizes {
		imgs[i] = scaleIcon(img, n)
	}
	return w.setToplevelIcon("", imgs)
}

// setToplevelIcon creates an xdg_toplevel_icon_v1 with the theme name
// (if not "") and one wl_shm buffer per square image, assigns it to the
// toplevel (applied with the next commit) and destroys it again: the
// toplevel keeps the icon, and the buffers may go once the icon object
// is gone.
func (w *Window) setToplevelIcon(name string, imgs []image.Image) error {
	mgr := w.iconMgr
	if mgr == nil || w.toplevel == nil || w.shm == nil {
		return errNoIconProtocol
	}
	c := w.c
	icon, err := c.create(mgr, opIconMgrCreateIcon, ifToplevelIcon, 1, nil,
		func(m *msg, icon *object) { m.u32(icon.id) })
	if err != nil {
		return err
	}
	if name != "" {
		c.request(icon, opIconSetName, func(m *msg) { m.str(name) })
	}
	var bufs []*shmBuffer
	for _, img := range imgs {
		r := img.Bounds()
		n := r.Dx()
		if n <= 0 || n != r.Dy() {
			continue
		}
		b, err := newShmBuffer(c, w.shm, n, n, shmFormatARGB8888, nil)
		if err != nil {
			break
		}
		putPremultipliedBGRA(b, img)
		bufs = append(bufs, b)
		c.request(icon, opIconAddBuffer, func(m *msg) { m.u32(b.obj.id).i32(1) }, b.obj)
	}
	err = c.request(mgr, opIconMgrSetIcon, func(m *msg) { m.u32(w.toplevel.id).u32(icon.id) }, w.toplevel, icon)
	c.destroy(icon, opIconDestroy)
	for _, b := range bufs {
		b.destroy(c)
	}
	return err
}

// putPremultipliedBGRA writes img into b as wl_shm ARGB8888
// (premultiplied alpha, little-endian B, G, R, A).
func putPremultipliedBGRA(b *shmBuffer, img image.Image) {
	r := img.Bounds()
	for y := 0; y < b.h && y < r.Dy(); y++ {
		row := b.data[y*b.stride:]
		for x := 0; x < b.w && x < r.Dx(); x++ {
			cr, cg, cb, ca := img.At(r.Min.X+x, r.Min.Y+y).RGBA()
			row[4*x], row[4*x+1], row[4*x+2], row[4*x+3] = byte(cb>>8), byte(cg>>8), byte(cr>>8), byte(ca>>8)
		}
	}
}

// scaleIcon resamples src to n×n (box filter when shrinking, nearest
// when enlarging), premultiplied.
func scaleIcon(src image.Image, n int) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(image.Rect(0, 0, n, n))
	sw, sh := b.Dx(), b.Dy()
	for y := 0; y < n; y++ {
		y0 := b.Min.Y + y*sh/n
		y1 := max(b.Min.Y+(y+1)*sh/n, y0+1)
		for x := 0; x < n; x++ {
			x0 := b.Min.X + x*sw/n
			x1 := max(b.Min.X+(x+1)*sw/n, x0+1)
			var r, g, bl, a, cnt uint64
			for sy := y0; sy < y1; sy++ {
				for sx := x0; sx < x1; sx++ {
					cr, cg, cb, ca := src.At(sx, sy).RGBA()
					r += uint64(cr)
					g += uint64(cg)
					bl += uint64(cb)
					a += uint64(ca)
					cnt++
				}
			}
			o := dst.PixOffset(x, y)
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = byte(r/cnt>>8), byte(g/cnt>>8), byte(bl/cnt>>8), byte(a/cnt>>8)
		}
	}
	return dst
}
