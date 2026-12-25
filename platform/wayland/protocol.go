//go:build linux

package wayland

// Protocol descriptions: the event signatures of every interface the
// client binds (needed to decode, and to consume file descriptors of,
// every incoming message) and the request opcodes it sends. Written by
// hand from wayland.xml, xdg-shell.xml and the staging/unstable protocols
// (xdg-decoration-unstable-v1, viewporter, fractional-scale-v1,
// cursor-shape-v1, primary-selection-unstable-v1).

type msgSig struct {
	name     string
	sig      string
	newIface *iface // interface of a server-created object ('n' argument)
}

type iface struct {
	name     string
	events   []msgSig
	requests []msgSig
}

var (
	ifDisplay = &iface{
		name: "wl_display",
		events: []msgSig{
			{name: "error", sig: "ous"},
			{name: "delete_id", sig: "u"},
		},
		requests: []msgSig{
			{name: "sync", sig: "n"},
			{name: "get_registry", sig: "n"},
		},
	}
	ifRegistry = &iface{
		name: "wl_registry",
		events: []msgSig{
			{name: "global", sig: "usu"},
			{name: "global_remove", sig: "u"},
		},
		requests: []msgSig{
			{name: "bind", sig: "usun"},
		},
	}
	ifCallback = &iface{
		name:   "wl_callback",
		events: []msgSig{{name: "done", sig: "u"}},
	}
	ifCompositor = &iface{
		name: "wl_compositor",
		requests: []msgSig{
			{name: "create_surface", sig: "n"},
			{name: "create_region", sig: "n"},
		},
	}
	ifSurface = &iface{
		name: "wl_surface",
		events: []msgSig{
			{name: "enter", sig: "o"},
			{name: "leave", sig: "o"},
			{name: "preferred_buffer_scale", sig: "i"},
			{name: "preferred_buffer_transform", sig: "u"},
		},
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "attach", sig: "?oii"},
			{name: "damage", sig: "iiii"},
			{name: "frame", sig: "n"},
			{name: "set_opaque_region", sig: "?o"},
			{name: "set_input_region", sig: "?o"},
			{name: "commit", sig: ""},
			{name: "set_buffer_transform", sig: "i"},
			{name: "set_buffer_scale", sig: "i"},
			{name: "damage_buffer", sig: "iiii"},
			{name: "offset", sig: "ii"},
		},
	}
	ifRegion = &iface{
		name: "wl_region",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "add", sig: "iiii"},
			{name: "subtract", sig: "iiii"},
		},
	}
	ifShm = &iface{
		name:   "wl_shm",
		events: []msgSig{{name: "format", sig: "u"}},
		requests: []msgSig{
			{name: "create_pool", sig: "nhi"},
			{name: "release", sig: ""},
		},
	}
	ifShmPool = &iface{
		name: "wl_shm_pool",
		requests: []msgSig{
			{name: "create_buffer", sig: "niiiiu"},
			{name: "destroy", sig: ""},
			{name: "resize", sig: "i"},
		},
	}
	ifBuffer = &iface{
		name:     "wl_buffer",
		events:   []msgSig{{name: "release", sig: ""}},
		requests: []msgSig{{name: "destroy", sig: ""}},
	}
	ifSeat = &iface{
		name: "wl_seat",
		events: []msgSig{
			{name: "capabilities", sig: "u"},
			{name: "name", sig: "s"},
		},
		requests: []msgSig{
			{name: "get_pointer", sig: "n"},
			{name: "get_keyboard", sig: "n"},
			{name: "get_touch", sig: "n"},
			{name: "release", sig: ""},
		},
	}
	ifPointer = &iface{
		name: "wl_pointer",
		events: []msgSig{
			{name: "enter", sig: "uoff"},
			{name: "leave", sig: "uo"},
			{name: "motion", sig: "uff"},
			{name: "button", sig: "uuuu"},
			{name: "axis", sig: "uuf"},
			{name: "frame", sig: ""},
			{name: "axis_source", sig: "u"},
			{name: "axis_stop", sig: "uu"},
			{name: "axis_discrete", sig: "ui"},
			{name: "axis_value120", sig: "ui"},
			{name: "axis_relative_direction", sig: "uu"},
		},
		requests: []msgSig{
			{name: "set_cursor", sig: "u?oii"},
			{name: "release", sig: ""},
		},
	}
	ifKeyboard = &iface{
		name: "wl_keyboard",
		events: []msgSig{
			{name: "keymap", sig: "uhu"},
			{name: "enter", sig: "uoa"},
			{name: "leave", sig: "uo"},
			{name: "key", sig: "uuuu"},
			{name: "modifiers", sig: "uuuuu"},
			{name: "repeat_info", sig: "ii"},
		},
		requests: []msgSig{
			{name: "release", sig: ""},
		},
	}
	ifOutput = &iface{
		name: "wl_output",
		events: []msgSig{
			{name: "geometry", sig: "iiiiissi"},
			{name: "mode", sig: "uiii"},
			{name: "done", sig: ""},
			{name: "scale", sig: "i"},
			{name: "name", sig: "s"},
			{name: "description", sig: "s"},
		},
		requests: []msgSig{
			{name: "release", sig: ""},
		},
	}
	ifDataDeviceManager = &iface{
		name: "wl_data_device_manager",
		requests: []msgSig{
			{name: "create_data_source", sig: "n"},
			{name: "get_data_device", sig: "no"},
		},
	}
	ifDataSource = &iface{
		name: "wl_data_source",
		events: []msgSig{
			{name: "target", sig: "?s"},
			{name: "send", sig: "sh"},
			{name: "cancelled", sig: ""},
			{name: "dnd_drop_performed", sig: ""},
			{name: "dnd_finished", sig: ""},
			{name: "action", sig: "u"},
		},
		requests: []msgSig{
			{name: "offer", sig: "s"},
			{name: "destroy", sig: ""},
			{name: "set_actions", sig: "u"},
		},
	}
	ifDataOffer = &iface{
		name: "wl_data_offer",
		events: []msgSig{
			{name: "offer", sig: "s"},
			{name: "source_actions", sig: "u"},
			{name: "action", sig: "u"},
		},
		requests: []msgSig{
			{name: "accept", sig: "u?s"},
			{name: "receive", sig: "sh"},
			{name: "destroy", sig: ""},
			{name: "finish", sig: ""},
			{name: "set_actions", sig: "uu"},
		},
	}
	ifDataDevice = &iface{
		name: "wl_data_device",
		events: []msgSig{
			{name: "data_offer", sig: "n", newIface: ifDataOffer},
			{name: "enter", sig: "uoff?o"},
			{name: "leave", sig: ""},
			{name: "motion", sig: "uff"},
			{name: "drop", sig: ""},
			{name: "selection", sig: "?o"},
		},
		requests: []msgSig{
			{name: "start_drag", sig: "?oo?ou"},
			{name: "set_selection", sig: "?ou"},
			{name: "release", sig: ""},
		},
	}
	ifWmBase = &iface{
		name:   "xdg_wm_base",
		events: []msgSig{{name: "ping", sig: "u"}},
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "create_positioner", sig: "n"},
			{name: "get_xdg_surface", sig: "no"},
			{name: "pong", sig: "u"},
		},
	}
	ifXdgSurface = &iface{
		name:   "xdg_surface",
		events: []msgSig{{name: "configure", sig: "u"}},
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "get_toplevel", sig: "n"},
			{name: "get_popup", sig: "n?oo"},
			{name: "set_window_geometry", sig: "iiii"},
			{name: "ack_configure", sig: "u"},
		},
	}
	ifToplevel = &iface{
		name: "xdg_toplevel",
		events: []msgSig{
			{name: "configure", sig: "iia"},
			{name: "close", sig: ""},
			{name: "configure_bounds", sig: "ii"},
			{name: "wm_capabilities", sig: "a"},
		},
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "set_parent", sig: "?o"},
			{name: "set_title", sig: "s"},
			{name: "set_app_id", sig: "s"},
			{name: "show_window_menu", sig: "ouii"},
			{name: "move", sig: "ou"},
			{name: "resize", sig: "ouu"},
			{name: "set_max_size", sig: "ii"},
			{name: "set_min_size", sig: "ii"},
			{name: "set_maximized", sig: ""},
			{name: "unset_maximized", sig: ""},
			{name: "set_fullscreen", sig: "?o"},
			{name: "unset_fullscreen", sig: ""},
			{name: "set_minimized", sig: ""},
		},
	}
	ifDecorationManager = &iface{
		name: "zxdg_decoration_manager_v1",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "get_toplevel_decoration", sig: "no"},
		},
	}
	ifToplevelDecoration = &iface{
		name:   "zxdg_toplevel_decoration_v1",
		events: []msgSig{{name: "configure", sig: "u"}},
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "set_mode", sig: "u"},
			{name: "unset_mode", sig: ""},
		},
	}
	ifViewporter = &iface{
		name: "wp_viewporter",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "get_viewport", sig: "no"},
		},
	}
	ifViewport = &iface{
		name: "wp_viewport",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "set_source", sig: "ffff"},
			{name: "set_destination", sig: "ii"},
		},
	}
	ifFractionalScaleMgr = &iface{
		name: "wp_fractional_scale_manager_v1",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "get_fractional_scale", sig: "no"},
		},
	}
	ifFractionalScale = &iface{
		name:     "wp_fractional_scale_v1",
		events:   []msgSig{{name: "preferred_scale", sig: "u"}},
		requests: []msgSig{{name: "destroy", sig: ""}},
	}
	ifCursorShapeManager = &iface{
		name: "wp_cursor_shape_manager_v1",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "get_pointer", sig: "no"},
			{name: "get_tablet_tool_v2", sig: "no"},
		},
	}
	ifCursorShapeDevice = &iface{
		name: "wp_cursor_shape_device_v1",
		requests: []msgSig{
			{name: "destroy", sig: ""},
			{name: "set_shape", sig: "uu"},
		},
	}
	ifPrimaryManager = &iface{
		name: "zwp_primary_selection_device_manager_v1",
		requests: []msgSig{
			{name: "create_source", sig: "n"},
			{name: "get_device", sig: "no"},
			{name: "destroy", sig: ""},
		},
	}
	ifPrimaryOffer = &iface{
		name:   "zwp_primary_selection_offer_v1",
		events: []msgSig{{name: "offer", sig: "s"}},
		requests: []msgSig{
			{name: "receive", sig: "sh"},
			{name: "destroy", sig: ""},
		},
	}
	ifPrimarySource = &iface{
		name: "zwp_primary_selection_source_v1",
		events: []msgSig{
			{name: "send", sig: "sh"},
			{name: "cancelled", sig: ""},
		},
		requests: []msgSig{
			{name: "offer", sig: "s"},
			{name: "destroy", sig: ""},
		},
	}
	ifPrimaryDevice = &iface{
		name: "zwp_primary_selection_device_v1",
		events: []msgSig{
			{name: "data_offer", sig: "n", newIface: ifPrimaryOffer},
			{name: "selection", sig: "?o"},
		},
		requests: []msgSig{
			{name: "set_selection", sig: "?ou"},
			{name: "destroy", sig: ""},
		},
	}
)

// Request opcodes.
const (
	// wl_display
	opDisplaySync        = 0
	opDisplayGetRegistry = 1
	// wl_registry
	opRegistryBind = 0
	// wl_compositor
	opCompositorCreateSurface = 0
	opCompositorCreateRegion  = 1
	// wl_surface
	opSurfaceDestroy        = 0
	opSurfaceAttach         = 1
	opSurfaceDamage         = 2
	opSurfaceFrame          = 3
	opSurfaceSetOpaque      = 4
	opSurfaceSetInput       = 5
	opSurfaceCommit         = 6
	opSurfaceSetBufferScale = 8
	opSurfaceDamageBuffer   = 9
	// wl_region
	opRegionDestroy = 0
	opRegionAdd     = 1
	// wl_shm
	opShmCreatePool = 0
	// wl_shm_pool
	opPoolCreateBuffer = 0
	opPoolDestroy      = 1
	// wl_buffer
	opBufferDestroy = 0
	// wl_seat
	opSeatGetPointer  = 0
	opSeatGetKeyboard = 1
	opSeatRelease     = 3
	// wl_pointer
	opPointerSetCursor = 0
	opPointerRelease   = 1
	// wl_keyboard
	opKeyboardRelease = 0
	// wl_output
	opOutputRelease = 0
	// wl_data_device_manager
	opDDMCreateSource = 0
	opDDMGetDevice    = 1
	// wl_data_source
	opSourceOffer   = 0
	opSourceDestroy = 1
	// wl_data_offer
	opOfferReceive = 1
	opOfferDestroy = 2
	// wl_data_device
	opDeviceSetSelection = 1
	opDeviceRelease      = 2
	// xdg_wm_base
	opWmBaseDestroy       = 0
	opWmBaseGetXdgSurface = 2
	opWmBasePong          = 3
	// xdg_surface
	opXdgSurfaceDestroy      = 0
	opXdgSurfaceGetToplevel  = 1
	opXdgSurfaceSetGeometry  = 3
	opXdgSurfaceAckConfigure = 4
	// xdg_toplevel
	opToplevelDestroy         = 0
	opToplevelSetTitle        = 2
	opToplevelSetAppID        = 3
	opToplevelShowWindowMenu  = 4
	opToplevelMove            = 5
	opToplevelResize          = 6
	opToplevelSetMinSize      = 8
	opToplevelSetMaximized    = 9
	opToplevelUnsetMaximized  = 10
	opToplevelSetFullscreen   = 11
	opToplevelUnsetFullscreen = 12
	opToplevelSetMinimized    = 13
	// zxdg_decoration_manager_v1
	opDecoMgrGetToplevelDecoration = 1
	// zxdg_toplevel_decoration_v1
	opDecoDestroy = 0
	opDecoSetMode = 1
	// wp_viewporter / wp_viewport
	opViewporterGetViewport = 1
	opViewportDestroy       = 0
	opViewportSetDest       = 2
	// wp_fractional_scale_manager_v1 / wp_fractional_scale_v1
	opFracMgrGetFractionalScale = 1
	opFracDestroy               = 0
	// wp_cursor_shape_manager_v1 / device
	opCursorShapeMgrGetPointer = 1
	opCursorShapeDestroy       = 0
	opCursorShapeSetShape      = 1
	// zwp_primary_selection_device_manager_v1
	opPrimaryMgrCreateSource = 0
	opPrimaryMgrGetDevice    = 1
	// zwp_primary_selection_device_v1
	opPrimaryDeviceSetSelection = 0
	opPrimaryDeviceDestroy      = 1
	// zwp_primary_selection_offer_v1
	opPrimaryOfferReceive = 0
	opPrimaryOfferDestroy = 1
	// zwp_primary_selection_source_v1
	opPrimarySourceOffer   = 0
	opPrimarySourceDestroy = 1
)

// Enum values.
const (
	shmFormatARGB8888 = 0
	shmFormatXRGB8888 = 1

	seatCapPointer  = 1
	seatCapKeyboard = 2

	keymapFormatXKBV1 = 1

	pointerButtonPressed = 1
	axisVertical         = 0
	axisHorizontal       = 1
	axisSourceWheel      = 0
	axisSourceFinger     = 1

	toplevelStateMaximized   = 1
	toplevelStateFullscreen  = 2
	toplevelStateTiledLeft   = 5
	toplevelStateTiledRight  = 6
	toplevelStateTiledTop    = 7
	toplevelStateTiledBottom = 8

	decorationModeClientSide = 1
	decorationModeServerSide = 2
)

// Linux input button codes.
const (
	btnLeft    = 0x110
	btnRight   = 0x111
	btnMiddle  = 0x112
	btnSide    = 0x113
	btnExtra   = 0x114
	btnForward = 0x115
	btnBack    = 0x116
)
