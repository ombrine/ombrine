package engine

import (
	"math"
	"strings"
	"time"

	"browser/dom"
	"browser/media/controls"
)

// Default media controls, interaction details (media.go has the rest):
//
//   - Dragging the seek bar thumb previews the position (thumb, time text
//     and a time bubble) and seeks when the button is released; dragging
//     the volume slider changes the volume as it moves. A press on either
//     starts the drag and jumps there (Chromium).
//   - During playback the controls of a video hide after
//     mediaIdleHide without pointer movement over it, even while the
//     pointer stays there; moving the pointer or a media key shows them.
//   - The context menu of a video or audio element offers Loop, Show
//     controls, Open in new tab, Save as and Copy address (MediaMenu).

// mediaIdleHide is Chromium's delay before the controls of a playing
// video hide while the pointer rests on it.
const mediaIdleHide = 2500 * time.Millisecond

// mediaControlsShown reports whether n draws its default controls: the
// controls attribute, unless the user changed it with "Show controls"
// in the context menu.
func mediaControlsShown(n *dom.Node) bool {
	if u, ok := n.UserData(fkMediaUI).(*mediaUI); ok && u.ctl != 0 {
		return u.ctl > 0
	}
	return n.HasAttribute("controls")
}

// mediaVisible applies the idle rule to the controls of a video.
func mediaVisible(u *mediaUI, paused bool) bool {
	if paused || u.menu != controls.MenuNone || u.drag != controls.None {
		return true
	}
	return u.hover && time.Since(u.lastMove) < mediaIdleHide
}

// mediaPointerMove notes pointer movement over a media element (the
// controls show again) and moves an active drag.
func (ds *docState) mediaPointerMove(target *dom.Node, d *MouseDetail) {
	if n := ds.mediaDrag; n != nil {
		ds.mediaDragMove(n, d)
		return
	}
	n := mediaAncestor(target)
	if n == nil {
		return
	}
	u := mediaUIOf(n)
	if time.Since(u.lastMove) >= mediaIdleHide {
		ds.p.dirty = true // the hidden controls show again
	}
	u.lastMove = time.Now()
}

// mediaPress starts a seek bar or volume drag on a left press over the
// controls; it reports true when it did (no text selection then).
func (ds *docState) mediaPress(target *dom.Node, d *MouseDetail) bool {
	n := mediaAncestor(target)
	if n == nil || d == nil || !mediaControlsShown(n) {
		return false
	}
	mw := ds.mediaWin()
	t := ds.layoutTree()
	if mw == nil || t == nil {
		return false
	}
	r, ok := t.ContentBox(n)
	if !ok {
		return false
	}
	s, ok := ds.controlsState(n)
	if !ok {
		return false
	}
	part, val := controls.HitTest(r, s, d.PageX, d.PageY)
	switch part {
	case controls.Timeline:
		if !(s.Duration > 0) || math.IsInf(s.Duration, 0) {
			return false
		}
	case controls.Volume:
		mw.MediaCommand(n, "volume", val)
		if s.Muted && val > 0 {
			mw.MediaCommand(n, "togglemute", 0)
		}
	default:
		return false
	}
	u := mediaUIOf(n)
	u.drag, u.dragFrac, u.menu = part, val, controls.MenuNone
	u.lastMove = time.Now()
	ds.mediaDrag, ds.lastMedia = n, n
	ds.p.dirty = true
	return true
}

// mediaDragMove follows the pointer during a drag.
func (ds *docState) mediaDragMove(n *dom.Node, d *MouseDetail) {
	u := mediaUIOf(n)
	mw := ds.mediaWin()
	t := ds.layoutTree()
	if !n.IsConnected() || n.OwnerDocument != ds.doc || mw == nil || t == nil || d == nil {
		ds.mediaRelease(false)
		return
	}
	r, ok := t.ContentBox(n)
	s, ok2 := ds.controlsState(n)
	if !ok || !ok2 {
		return
	}
	v, ok := controls.TrackFraction(r, s, u.drag, d.PageX)
	if !ok || v == u.dragFrac {
		return
	}
	u.dragFrac = v
	u.lastMove = time.Now()
	if u.drag == controls.Volume {
		mw.MediaCommand(n, "volume", v)
		if s.Muted && v > 0 {
			mw.MediaCommand(n, "togglemute", 0)
		}
	}
	ds.p.dirty = true
}

// mediaRelease ends a drag (the button went up: commit seeks to the
// previewed position).
func (ds *docState) mediaRelease(commit bool) {
	n := ds.mediaDrag
	if n == nil {
		return
	}
	ds.mediaDrag = nil
	u := mediaUIOf(n)
	part, v := u.drag, u.dragFrac
	u.drag = controls.None
	u.dragEnd = time.Now()
	ds.p.dirty = true
	mw := ds.mediaWin()
	if !commit || part != controls.Timeline || mw == nil || !n.IsConnected() {
		return
	}
	if st, ok := mw.MediaElementState(n); ok && st.Duration > 0 && !math.IsInf(st.Duration, 0) {
		mw.MediaCommand(n, "seek", v*st.Duration)
	}
}

// mediaClickAfterDrag reports whether a click on n is the end of a drag
// just committed by mediaRelease (it must not act again).
func mediaClickAfterDrag(n *dom.Node) bool {
	u, ok := n.UserData(fkMediaUI).(*mediaUI)
	if !ok || u.dragEnd.IsZero() {
		return false
	}
	recent := time.Since(u.dragEnd) < 500*time.Millisecond
	u.dragEnd = time.Time{}
	return recent
}

// ---------------------------------------------------------------------------
// Context menu

// MediaMenu describes the video or audio element under a right click
// (ContextMenu.Media).
type MediaMenu struct {
	Video bool
	// URL is the media's address (its src or first <source>; "" if none).
	URL      string
	Loop     bool
	Controls bool // the default controls show
}

// Media context menu commands (Page.ContextCommand).
const (
	CmdMediaLoop     = "media-loop"     // toggle the loop attribute
	CmdMediaControls = "media-controls" // show or hide the default controls
)

// mediaURL returns the address of a media element: its src attribute,
// else the first <source> child with one.
func mediaURL(n *dom.Node) string {
	if u := n.ResolveURLAttr("src"); u != "" {
		return u
	}
	i := 0
	for c := n.FirstChild; c != nil && i < 64; c, i = c.NextSibling, i+1 {
		if c.IsHTMLElement("source") {
			if u := c.ResolveURLAttr("src"); u != "" {
				return u
			}
		}
	}
	return ""
}

// mediaMenuFor fills the media part of a context menu on target (nil if
// no media element is under it).
func mediaMenuFor(target *dom.Node) (*MediaMenu, *dom.Node) {
	n := mediaAncestor(target)
	if n == nil {
		return nil, nil
	}
	m := &MediaMenu{Video: n.IsHTMLElement("video"), URL: mediaURL(n), Loop: n.HasAttribute("loop"), Controls: mediaControlsShown(n)}
	if len(m.URL) > 8192 || strings.HasPrefix(strings.ToLower(m.URL), "javascript:") {
		m.URL = ""
	}
	return m, n
}

// mediaMenuCommand runs a media command of the open context menu; it
// reports whether cmd was one.
func (ds *docState) mediaMenuCommand(n *dom.Node, cmd string) bool {
	switch cmd {
	case CmdMediaLoop, CmdMediaControls:
	default:
		return false
	}
	if n == nil || !n.IsConnected() || n.OwnerDocument != ds.doc {
		return true
	}
	switch cmd {
	case CmdMediaLoop:
		if n.HasAttribute("loop") {
			n.RemoveAttribute("loop")
		} else {
			n.SetAttribute("loop", "")
		}
	case CmdMediaControls:
		u := mediaUIOf(n)
		if mediaControlsShown(n) {
			u.ctl = -1
		} else {
			u.ctl = 1
		}
		u.lastMove = time.Now()
		ds.p.dirty = true
	}
	return true
}
