//go:build linux || ios

package android

import (
	"bytes"

	"browser/platform/internal/ptypes"
)

const (
	videoLayerFlagVisible = 1
	videoMinCoord         = -16384
	videoMaxCoord         = 32768
)

// encodeVideoLayers validates, bounds (at most MaxVideoLayers, unique
// non-zero IDs, clamped coordinates) and encodes a G_VIDEO_LAYERS payload.
func encodeVideoLayers(layers []ptypes.VideoLayer) []byte {
	var valid [ptypes.MaxVideoLayers]ptypes.VideoLayer
	n := 0
	for _, l := range layers {
		if n >= ptypes.MaxVideoLayers || l.ID == 0 {
			continue
		}
		dup := false
		for i := 0; i < n; i++ {
			if valid[i].ID == l.ID {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		dx0 := clampInt(l.Dst.Min.X, videoMinCoord, videoMaxCoord)
		dy0 := clampInt(l.Dst.Min.Y, videoMinCoord, videoMaxCoord)
		dx1 := clampInt(l.Dst.Max.X, dx0, min(videoMaxCoord, dx0+maxDim))
		dy1 := clampInt(l.Dst.Max.Y, dy0, min(videoMaxCoord, dy0+maxDim))
		cx0 := clampInt(l.Clip.Min.X, 0, maxDim)
		cy0 := clampInt(l.Clip.Min.Y, 0, maxDim)
		cx1 := clampInt(l.Clip.Max.X, cx0, maxDim)
		cy1 := clampInt(l.Clip.Max.Y, cy0, maxDim)
		vis := l.Visible && dx1 > dx0 && dy1 > dy0 && cx1 > cx0 && cy1 > cy0
		l.Dst.Min.X, l.Dst.Min.Y, l.Dst.Max.X, l.Dst.Max.Y = dx0, dy0, dx1, dy1
		l.Clip.Min.X, l.Clip.Min.Y, l.Clip.Max.X, l.Clip.Max.Y = cx0, cy0, cx1, cy1
		l.Visible = vis
		valid[n] = l
		n++
	}
	e := new(enc).u32(uint32(n))
	for i := 0; i < n; i++ {
		l := valid[i]
		var flags uint32
		if l.Visible {
			flags |= videoLayerFlagVisible
		}
		e.u32(l.ID).
			i32(l.Dst.Min.X).i32(l.Dst.Min.Y).i32(l.Dst.Max.X).i32(l.Dst.Max.Y).
			i32(l.Clip.Min.X).i32(l.Clip.Min.Y).i32(l.Clip.Max.X).i32(l.Clip.Max.Y).
			u32(flags).i32(l.Z)
	}
	return e.b
}

// SetVideoLayers updates the shell's hardware video SurfaceViews
// (ptypes.VideoLayerer). Identical updates are deduplicated.
func (w *Window) SetVideoLayers(layers []ptypes.VideoLayer) {
	b := encodeVideoLayers(layers)
	w.vlMu.Lock()
	if bytes.Equal(b, w.vlLast) {
		w.vlMu.Unlock()
		return
	}
	w.vlLast = b
	w.vlMu.Unlock()
	w.c.send(gVideoLayers, b)
}

var _ ptypes.VideoLayerer = (*Window)(nil)
