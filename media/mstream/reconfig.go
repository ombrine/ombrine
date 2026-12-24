package mstream

// Reconfigurable is an optional Source extension: a capture device that
// can switch its native format while it runs (applyConstraints asking for
// a size or rate the current mode cannot give, as Chromium restarts the
// device source with a new format).
//
// Reconfiguration is only attempted when the device has a single user:
// this source is its only consumer (Exclusive) and the applying track is
// the source's only live track. Otherwise the track keeps adapting
// (cropping, scaling, decimating) the current format.
type Reconfigurable interface {
	// DeviceFormats describes the device with every native mode (the
	// selection candidates of a reconfiguration).
	DeviceFormats() Device
	// Exclusive reports whether no other source shares the device.
	Exclusive() bool
	// Reconfigure switches the device to f and returns the format in
	// effect (the old one when switching failed but the device still
	// runs). It may block (a device reopen) and must not be called on an
	// event loop.
	Reconfigure(f Format) (Format, error)
}

// WouldReconfigure reports whether ApplyConstraints(c) would switch the
// device format (so that a caller on an event loop runs it off the loop).
func (t *Track) WouldReconfigure(c Constraints) bool {
	_, ok := t.reconfigTarget(c)
	return ok
}

// reconfigTarget returns the native format a reconfiguration for c
// would pick, when the track may reconfigure its device and that format
// differs from the current one.
func (t *Track) reconfigTarget(c Constraints) (Format, bool) {
	if t.kind != Video || t.src == nil || c.Empty() || t.ReadyState() == Ended {
		return Format{}, false
	}
	rs, ok := t.src.(Reconfigurable)
	if !ok || !rs.Exclusive() || LiveTracks(t.src) != 1 {
		return Format{}, false
	}
	d := rs.DeviceFormats()
	if len(d.Formats) < 2 {
		return Format{}, false
	}
	d.Kind = Video
	sel, err := SelectSettings([]Device{d}, Video, c)
	if err != nil {
		return Format{}, false
	}
	ss := t.src.Settings()
	cur := Format{ss.Width, ss.Height, ss.FrameRate}
	if sameFormat(sel.Format, cur) {
		return Format{}, false
	}
	return sel.Format, true
}

func sameFormat(a, b Format) bool {
	d := a.FPS - b.FPS
	return a.Width == b.Width && a.Height == b.Height && d < 0.5 && d > -0.5
}
