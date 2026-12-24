package pulse

import (
	"strconv"
	"strings"

	"browser/internal/brand"
	"browser/platform/internal/ptypes"
)

// Introspection for capture: server info (default sink/source), source
// and sink lists, single source/sink lookups, and the device list the
// capture backend reports. Every reply is untrusted: list lengths, port
// counts, property lists and strings are bounded, and a malformed entry
// fails the whole reply instead of being half parsed.

const (
	cmdGetSinkInfo       = 21
	cmdGetSinkInfoList   = 22
	cmdGetSourceInfo     = 23
	cmdGetSourceInfoList = 24

	maxListEntries = 4096 // devices parsed from one list reply
	maxPorts       = 1024 // ports per device
	maxFormats     = 64   // format infos per device (the count is a u8)
	maxDeviceName  = 1024 // longest source/sink name we turn into an id
	maxGroupBytes  = 256  // longest bus path used as a group id

	devicePrefix = "pulse:"
)

// serverInfo is the part of GET_SERVER_INFO capture needs.
type serverInfo struct {
	defaultSink, defaultSource string
}

func parseServerInfo(r *tsReader) (serverInfo, error) {
	r.str() // package name
	r.str() // package version
	r.str() // user name
	r.str() // host name
	r.sampleSpec()
	sink := r.str()
	source := r.str()
	r.u32() // cookie
	if r.err != nil {
		return serverInfo{}, errProtocol
	}
	return serverInfo{defaultSink: sink, defaultSource: source}, nil
}

// devInfo is one source or sink.
type devInfo struct {
	index      uint32
	name, desc string
	format     uint8
	channels   uint8
	rate       uint32
	// monitor is, for a source, the index of the sink it monitors
	// (invalidIndex for a real input); for a sink, its monitor source.
	monitor     uint32
	monitorName string
	driver      string
	card        uint32
	busPath     string
	sysfsPath   string
}

func (d *devInfo) isMonitorSource() bool { return d.monitor != invalidIndex }

// volume skips a pa_volume_t ('V' + u32).
func (r *tsReader) volume() {
	if r.tag(tagVolume) {
		r.take(4)
	}
}

// propValues reads a property list, returning the string values of the
// wanted keys (others are skipped). Values are stored with their NUL.
func (r *tsReader) propValues(want ...string) map[string]string {
	if !r.tag(tagPropList) {
		return nil
	}
	var out map[string]string
	for i := 0; i <= maxPropEntries; i++ {
		if r.err != nil {
			return nil
		}
		if len(r.b) > 0 && r.b[0] == tagStringNull {
			r.b = r.b[1:]
			return out
		}
		k := r.str()
		n := r.u32()
		v := r.arbitrary()
		if r.err != nil {
			return nil
		}
		if uint32(len(v)) != n {
			r.fail()
			return nil
		}
		for _, w := range want {
			if k == w {
				if out == nil {
					out = map[string]string{}
				}
				out[k] = strings.TrimSuffix(string(v), "\x00")
			}
		}
	}
	r.fail()
	return nil
}

// parseDevice reads one source (sink=false) or sink entry as
// protocol-native.c's source_fill_tagstruct/sink_fill_tagstruct write it
// for the negotiated version.
func parseDevice(r *tsReader, ver uint32, sink bool) (devInfo, bool) {
	var d devInfo
	d.index = r.u32()
	d.name = r.str()
	if d.desc = r.str(); d.desc == "(null)" { // pa_strnull
		d.desc = ""
	}
	d.format, d.channels, d.rate = r.sampleSpec()
	r.channelMap()
	r.u32() // owner module
	r.cvolume()
	r.boolean() // mute
	d.monitor = r.u32()
	d.monitorName = r.str()
	r.usec() // latency
	d.driver = r.str()
	r.u32() // flags
	d.card = invalidIndex
	if ver >= 13 {
		props := r.propValues("device.bus_path", "device.description", "sysfs.path")
		d.busPath = props["device.bus_path"]
		d.sysfsPath = props["sysfs.path"]
		if d.desc == "" {
			d.desc = props["device.description"]
		}
		r.usec() // requested latency
	}
	if ver >= 15 {
		r.volume() // base volume
		r.u32()    // state
		r.u32()    // volume steps
		d.card = r.u32()
	}
	if ver >= 16 {
		n := r.u32()
		if n > maxPorts {
			r.fail()
		}
		for i := uint32(0); i < n && r.err == nil; i++ {
			r.str() // name
			r.str() // description
			r.u32() // priority
			if ver >= 24 {
				r.u32() // available
				if ver >= 34 {
					r.str() // availability group
					r.u32() // type
				}
			}
		}
		r.str() // active port
	}
	if (sink && ver >= 21) || (!sink && ver >= 22) {
		n := int(r.u8())
		if n > maxFormats {
			r.fail()
		}
		for i := 0; i < n && r.err == nil; i++ {
			r.formatInfo()
		}
	}
	return d, r.err == nil
}

// parseDeviceList reads a GET_SOURCE_INFO_LIST / GET_SINK_INFO_LIST
// reply (entries until the end of the tagstruct).
func parseDeviceList(r *tsReader, ver uint32, sink bool) ([]devInfo, error) {
	var out []devInfo
	for len(r.b) > 0 && len(out) < maxListEntries {
		d, ok := parseDevice(r, ver, sink)
		if !ok {
			return nil, errProtocol
		}
		out = append(out, d)
	}
	return out, nil
}

func getServerInfo(c *conn) (serverInfo, error) {
	r, err := c.call(cmdGetServerInfo, nil)
	if err != nil {
		return serverInfo{}, err
	}
	return parseServerInfo(r)
}

func getDeviceList(c *conn, sink bool) ([]devInfo, error) {
	cmd := uint32(cmdGetSourceInfoList)
	if sink {
		cmd = cmdGetSinkInfoList
	}
	r, err := c.call(cmd, nil)
	if err != nil {
		return nil, err
	}
	return parseDeviceList(r, c.version, sink)
}

// getDevice looks one source or sink up by index (name "") or by name.
func getDevice(c *conn, sink bool, index uint32, name string) (devInfo, error) {
	cmd := uint32(cmdGetSourceInfo)
	if sink {
		cmd = cmdGetSinkInfo
	}
	r, err := c.call(cmd, func(w *tsWriter) {
		if name != "" {
			w.u32(invalidIndex)
			w.str(name)
		} else {
			w.u32(index)
			w.strNull()
		}
	})
	if err != nil {
		return devInfo{}, err
	}
	d, ok := parseDevice(r, c.version, sink)
	if !ok {
		return devInfo{}, errProtocol
	}
	return d, nil
}

// Devices lists the server's sources (AudioInput, monitor sources
// excluded) and sinks (AudioOutput), each kind with the default device
// first and at most ptypes.MaxCaptureDevices entries. Ids are
// "pulse:<name>". Without a reachable server the error wraps
// ptypes.ErrNoCapture.
func Devices() ([]ptypes.DeviceInfo, error) {
	c, err := dial(brand.Name)
	if err != nil {
		return nil, captureError(err, ptypes.ErrNoCapture)
	}
	defer c.close(errClosed)
	return listDevices(c)
}

func listDevices(c *conn) ([]ptypes.DeviceInfo, error) {
	si, err := getServerInfo(c)
	if err != nil {
		return nil, captureError(err, ptypes.ErrNoCapture)
	}
	sources, err := getDeviceList(c, false)
	if err != nil {
		return nil, captureError(err, ptypes.ErrNoCapture)
	}
	sinks, err := getDeviceList(c, true)
	if err != nil {
		return nil, captureError(err, ptypes.ErrNoCapture)
	}
	return buildDevices(si, sources, sinks), nil
}

// validDeviceName reports whether a server-provided name can become a
// device id.
func validDeviceName(s string) bool {
	if s == "" || len(s) > maxDeviceName {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

func buildDevices(si serverInfo, sources, sinks []devInfo) []ptypes.DeviceInfo {
	out := appendKind(nil, ptypes.AudioInput, si.defaultSource, sources)
	return appendKind(out, ptypes.AudioOutput, si.defaultSink, sinks)
}

func appendKind(out []ptypes.DeviceInfo, kind ptypes.DeviceKind, def string, devs []devInfo) []ptypes.DeviceInfo {
	seen := map[string]bool{}
	var list []ptypes.DeviceInfo
	defAt := -1
	for i := range devs {
		d := &devs[i]
		if kind == ptypes.AudioInput && d.isMonitorSource() {
			continue
		}
		if !validDeviceName(d.name) || seen[d.name] {
			continue
		}
		seen[d.name] = true
		label := d.desc
		if label == "" {
			label = d.name
		}
		info := ptypes.DeviceInfo{
			ID:      devicePrefix + d.name,
			Kind:    kind,
			Label:   ptypes.TruncateLabel(label),
			GroupID: groupID(d),
		}
		if d.rate > 0 && d.rate <= 4*ptypes.AudioMaxRate {
			info.SampleRate = int(d.rate)
		}
		if d.channels > 0 && d.channels <= channelsMax {
			info.Channels = int(d.channels)
		}
		if d.name == def && defAt < 0 {
			info.Default = true
			defAt = len(list)
		}
		list = append(list, info)
	}
	if defAt > 0 {
		d := list[defAt]
		copy(list[1:defAt+1], list[:defAt])
		list[0] = d
	}
	if len(list) > ptypes.MaxCaptureDevices {
		list = list[:ptypes.MaxCaptureDevices]
	}
	return append(out, list...)
}

// groupID derives the physical-product id: the sysfs path of the device
// (the same string the V4L2 backend uses, so a webcam's microphone groups
// with its camera), else the bus path, else the card index, else none.
func groupID(d *devInfo) string {
	if g := sysfsGroup(d.sysfsPath); g != "" {
		return g
	}
	if d.busPath != "" && len(d.busPath) <= maxGroupBytes && validDeviceName(d.busPath) {
		return devicePrefix + "bus:" + d.busPath
	}
	if d.card != invalidIndex {
		return devicePrefix + "card:" + strconv.FormatUint(uint64(d.card), 10)
	}
	return ""
}

// sysfsGroup turns an ALSA card's sysfs.path
// ("/devices/pci0000:00/0000:00:14.0/usb3/3-1/3-1:1.0/sound/card1") into
// the device path the V4L2 backend reports as GroupID: cut at "/sound/"
// and drop a trailing USB interface component ("3-1:1.0"), giving
// "/devices/pci0000:00/0000:00:14.0/usb3/3-1". "" if it does not look
// like a sysfs device path.
func sysfsGroup(p string) string {
	if !strings.HasPrefix(p, "/devices/") || len(p) > maxGroupBytes || !validDeviceName(p) {
		return ""
	}
	if i := strings.Index(p, "/sound/"); i >= 0 {
		p = p[:i]
	}
	if i := strings.LastIndexByte(p, '/'); i > 0 && isUSBInterface(p[i+1:]) {
		p = p[:i]
	}
	if p == "/devices" {
		return ""
	}
	return p
}

// isUSBInterface matches a USB interface sysfs name: bus-port[.port...]:config.interface.
func isUSBInterface(s string) bool {
	dev, ifc, ok := strings.Cut(s, ":")
	if !ok {
		return false
	}
	bus, ports, ok := strings.Cut(dev, "-")
	cfg, num, ok2 := strings.Cut(ifc, ".")
	return ok && ok2 && digits(bus, false) && digits(ports, true) && digits(cfg, false) && digits(num, false)
}

func digits(s string, dots bool) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !(s[i] >= '0' && s[i] <= '9') && !(dots && s[i] == '.' && i > 0 && i < len(s)-1) {
			return false
		}
	}
	return true
}
