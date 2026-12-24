package webapi

import (
	"time"

	"browser/dom"
)

// Hardware video layer coordination between engine and media/pipeline
// (Android SurfaceView direct-to-Surface decoding).

// VideoHardwareEligible reports whether <video> node n is eligible on the
// media side for a hardware Surface layer (not a live MediaStream, not
// showing a poster, no script pixel readback, platform codecs allowed, and
// not using a pure-Go fallback decoder).
func (w *Window) VideoHardwareEligible(n *dom.Node) (eligible, playing bool, reason string) {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w || !m.video {
		return false, false, "not-video"
	}
	if m.pixelRead {
		return false, false, "pixel-read"
	}
	if m.srcIsMediaStream() || w.lives()[m] != nil {
		return false, false, "mediastream"
	}
	if m.showPoster && m.n.HasAttribute("poster") {
		return false, false, "poster"
	}
	if w.noPlatformVideo() {
		return false, false, "platform-disallowed"
	}
	if m.player == nil || m.readyState < haveMetadata {
		return false, false, "no-player"
	}
	if impl, _ := m.player.VideoDecoderImpl(); impl != "" && impl != "mediacodec" {
		return false, false, "not-mediacodec"
	}
	playing = !m.paused && !m.endedPlayback()
	return true, playing, ""
}

// SetVideoHardwareLayer directs n's player to decode to hardware Surface
// layerID (>0) or back to software CPU frames (0).
func (w *Window) SetVideoHardwareLayer(n *dom.Node, layerID uint32) {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w || !m.video {
		return
	}
	if m.pixelRead {
		layerID = 0
	}
	if m.hwLayerID == layerID {
		return
	}
	m.hwLayerID = layerID
	if layerID == 0 {
		m.hadHwHole = false
	}
	if m.player != nil {
		m.player.SetSurfaceLayer(layerID)
	}
}

// VideoHardwareLayerActive reports the active hardware layer ID when n is
// actively presenting frames to its hardware Surface (safe to punch the
// transparent hole in the page).
func (w *Window) VideoHardwareLayerActive(n *dom.Node) (uint32, bool) {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w || !m.video || m.player == nil || m.hwLayerID == 0 || m.pixelRead {
		return 0, false
	}
	if m.showPoster && m.n.HasAttribute("poster") {
		return 0, false
	}
	id, active := m.player.HardwareLayer()
	if !active || id != m.hwLayerID {
		return 0, false
	}
	return id, true
}

// noteVideoPixelRead marks a <video> as read by script (canvas drawImage,
// createPattern, createImageBitmap, WebGL texImage2D, new VideoFrame) and
// immediately switches it back to the software CPU decode path.
func (w *Window) noteVideoPixelRead(n *dom.Node) {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w || !m.video {
		return
	}
	wasHW := m.hwLayerID != 0 || m.hadHwHole
	m.pixelRead = true
	m.hwLayerID = 0
	m.hadHwHole = false
	if m.player != nil {
		m.player.SetSurfaceLayer(0)
		if wasHW {
			waitSoftwareFrame(m)
		}
	}
	if wasHW {
		m.repaint()
	}
}

// pixelReadWait bounds how long the first pixel read of a video that was
// on a hardware layer waits for the first CPU frame (the decoder switches
// back from a key frame); without it that read would draw nothing.
const pixelReadWait = 300 * time.Millisecond

func waitSoftwareFrame(m *mediaEl) {
	deadline := time.Now().Add(pixelReadWait)
	for i := 0; i < 100 && time.Now().Before(deadline); i++ {
		m.player.Update() // shows the first CPU frame once decoded
		if m.player.HasSoftwareFrame() {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
}
