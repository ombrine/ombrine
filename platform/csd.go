package platform

import "browser/platform/internal/ptypes"

// Client-side window management (ptypes/csd.go): optionally implemented
// by backends that may run without server-side window decorations
// (Wayland).
type (
	ResizeEdge       = ptypes.ResizeEdge
	WindowFrameState = ptypes.WindowFrameState
	WindowFrameEvent = ptypes.WindowFrameEvent
	WindowFramer     = ptypes.WindowFramer
)

const (
	ResizeEdgeNone        = ptypes.ResizeEdgeNone
	ResizeEdgeTop         = ptypes.ResizeEdgeTop
	ResizeEdgeBottom      = ptypes.ResizeEdgeBottom
	ResizeEdgeLeft        = ptypes.ResizeEdgeLeft
	ResizeEdgeTopLeft     = ptypes.ResizeEdgeTopLeft
	ResizeEdgeBottomLeft  = ptypes.ResizeEdgeBottomLeft
	ResizeEdgeRight       = ptypes.ResizeEdgeRight
	ResizeEdgeTopRight    = ptypes.ResizeEdgeTopRight
	ResizeEdgeBottomRight = ptypes.ResizeEdgeBottomRight
)
