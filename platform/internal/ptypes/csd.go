package ptypes

// ResizeEdge is a bitmask of window edges for interactive resizing
// (Wayland xdg_toplevel.resize) and for tiled edges (xdg_toplevel
// tiled_* states). Its values match xdg_toplevel.resize_edge.
type ResizeEdge uint32

const (
	ResizeEdgeNone        ResizeEdge = 0
	ResizeEdgeTop         ResizeEdge = 1
	ResizeEdgeBottom      ResizeEdge = 2
	ResizeEdgeLeft        ResizeEdge = 4
	ResizeEdgeTopLeft     ResizeEdge = ResizeEdgeTop | ResizeEdgeLeft
	ResizeEdgeBottomLeft  ResizeEdge = ResizeEdgeBottom | ResizeEdgeLeft
	ResizeEdgeRight       ResizeEdge = 8
	ResizeEdgeTopRight    ResizeEdge = ResizeEdgeTop | ResizeEdgeRight
	ResizeEdgeBottomRight ResizeEdge = ResizeEdgeBottom | ResizeEdgeRight
)

// WindowFrameState describes a window's client-side decoration and
// tiling, maximized and fullscreen states.
type WindowFrameState struct {
	// ClientDecorated is true when the window system draws no server-side
	// title bar or borders (Wayland without server-side xdg-decoration).
	ClientDecorated bool
	Maximized       bool
	Fullscreen      bool
	// Tiled is the bitmask of edges tiled against a screen edge or
	// another window (ResizeEdgeTop/Bottom/Left/Right).
	Tiled ResizeEdge
}

// WindowFrameEvent reports that a window's WindowFrameState changed
// (decoration mode, maximized, fullscreen or tiled state).
type WindowFrameEvent struct {
	State WindowFrameState
}

func (WindowFrameEvent) isEvent() {}

// WindowFramer is optionally implemented by windows that support
// client-side window management when no server-side decorations are in
// effect (Wayland without server-side xdg-decoration).
//
// serial is the MouseEvent.Serial of the triggering pointer button press
// (0 falls back to the backend's latest pointer button press serial).
// x and y for ShowWindowMenu are window device pixels.
type WindowFramer interface {
	WindowFrameState() WindowFrameState
	StartMove(serial uint32)
	StartResize(edge ResizeEdge, serial uint32)
	Minimize()
	SetMaximized(on bool)
	ShowWindowMenu(x, y int, serial uint32)
}
