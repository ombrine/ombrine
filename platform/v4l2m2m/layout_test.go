//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"runtime"
	"testing"
	"unsafe"
)

// Expected videodev2.h layouts, from a dev-only C checker compiled with
// gcc (x86_64, -m32) and clang (-target aarch64-linux-gnu,
// armv7a-linux-gnueabihf, i686-linux-gnu) against linux 6.12 UAPI
// headers: sizeof / offsetof of every struct and field the package uses,
// and the resulting ioctl numbers. riscv64 and loong64 are LP64 with the
// generic ioctl encoding, like arm64.
type layoutWant struct {
	format, formatFmt                                                          uintptr
	plane, planeDataOffset, planeReserved                                      uintptr
	buffer, bufTimestamp, bufTimecode, bufSequence, bufMemory, bufM, bufLength uintptr
	bufReserved2, bufRequestFD                                                 uintptr
	event, evU, evPending, evSequence, evTimestamp, evID, evReserved           uintptr
	extControls, extControlsControls                                           uintptr
	sFmt, qbuf, dqevent, sExtCtrls                                             uintptr
}

var (
	layout64 = layoutWant{
		format: 208, formatFmt: 8,
		plane: 64, planeDataOffset: 16, planeReserved: 20,
		buffer: 88, bufTimestamp: 24, bufTimecode: 40, bufSequence: 56, bufMemory: 60, bufM: 64, bufLength: 72,
		bufReserved2: 76, bufRequestFD: 80,
		event: 136, evU: 8, evPending: 72, evSequence: 76, evTimestamp: 80, evID: 96, evReserved: 100,
		extControls: 32, extControlsControls: 24,
		sFmt: 0xc0d05605, qbuf: 0xc058560f, dqevent: 0x80885659, sExtCtrls: 0xc0205648,
	}
	layout386 = layoutWant{
		format: 204, formatFmt: 4,
		plane: 60, planeDataOffset: 12, planeReserved: 16,
		buffer: 68, bufTimestamp: 20, bufTimecode: 28, bufSequence: 44, bufMemory: 48, bufM: 52, bufLength: 56,
		bufReserved2: 60, bufRequestFD: 64,
		event: 120, evU: 4, evPending: 68, evSequence: 72, evTimestamp: 76, evID: 84, evReserved: 88,
		extControls: 24, extControlsControls: 20,
		sFmt: 0xc0cc5605, qbuf: 0xc044560f, dqevent: 0x80785659, sExtCtrls: 0xc0185648,
	}
	layoutARM = func() layoutWant {
		l := layout386
		l.event, l.evU, l.evPending, l.evSequence, l.evTimestamp, l.evID, l.evReserved = 128, 8, 72, 76, 80, 88, 92
		l.dqevent = 0x80805659
		return l
	}()
)

func TestLayout(t *testing.T) {
	var want layoutWant
	switch runtime.GOARCH {
	case "386":
		want = layout386
	case "arm":
		want = layoutARM
	default:
		want = layout64
	}
	var fm v4l2Format
	var pl v4l2Plane
	var b v4l2Buffer
	var ev v4l2Event
	var ec v4l2ExtControls
	got := layoutWant{
		format: unsafe.Sizeof(fm), formatFmt: unsafe.Offsetof(fm.Fmt),
		plane: unsafe.Sizeof(pl), planeDataOffset: unsafe.Offsetof(pl.DataOffset), planeReserved: unsafe.Offsetof(pl.Reserved),
		buffer: unsafe.Sizeof(b), bufTimestamp: unsafe.Offsetof(b.Timestamp), bufTimecode: unsafe.Offsetof(b.Timecode),
		bufSequence: unsafe.Offsetof(b.Sequence), bufMemory: unsafe.Offsetof(b.Memory), bufM: unsafe.Offsetof(b.M),
		bufLength: unsafe.Offsetof(b.Length), bufReserved2: unsafe.Offsetof(b.Reserved2), bufRequestFD: unsafe.Offsetof(b.RequestFD),
		event: unsafe.Sizeof(ev), evU: unsafe.Offsetof(ev.U), evPending: unsafe.Offsetof(ev.Pending), evSequence: unsafe.Offsetof(ev.Sequence),
		evTimestamp: unsafe.Offsetof(ev.Timestamp), evID: unsafe.Offsetof(ev.ID), evReserved: unsafe.Offsetof(ev.Reserved),
		extControls: unsafe.Sizeof(ec), extControlsControls: unsafe.Offsetof(ec.Controls),
		sFmt: vidiocSFmt, qbuf: vidiocQbuf, dqevent: vidiocDqevent, sExtCtrls: vidiocSExtCtrls,
	}
	if got != want {
		t.Errorf("%s layout:\n got %+v\nwant %+v", runtime.GOARCH, got, want)
	}

	// Layouts identical on every port.
	var c v4l2Capability
	var fd v4l2Fmtdesc
	var fs v4l2Frmsizeenum
	var px v4l2PixFormat
	var mp v4l2PixFormatMplane
	var rb v4l2Requestbuffers
	var x v4l2ExtControl
	var q v4l2Queryctrl
	var dc v4l2DecoderCmd
	var s v4l2Selection
	var sp v4l2Streamparm
	var op v4l2Outputparm
	common := []struct {
		name      string
		got, want uintptr
	}{
		{"sizeof v4l2_capability", unsafe.Sizeof(c), 104},
		{"v4l2_capability.version", unsafe.Offsetof(c.Version), 80},
		{"v4l2_capability.capabilities", unsafe.Offsetof(c.Capabilities), 84},
		{"v4l2_capability.device_caps", unsafe.Offsetof(c.DeviceCaps), 88},
		{"sizeof v4l2_fmtdesc", unsafe.Sizeof(fd), 64},
		{"v4l2_fmtdesc.flags", unsafe.Offsetof(fd.Flags), 8},
		{"v4l2_fmtdesc.description", unsafe.Offsetof(fd.Description), 12},
		{"v4l2_fmtdesc.pixelformat", unsafe.Offsetof(fd.Pixelformat), 44},
		{"sizeof v4l2_frmsizeenum", unsafe.Sizeof(fs), 44},
		{"v4l2_frmsizeenum.type", unsafe.Offsetof(fs.Type), 8},
		{"v4l2_frmsizeenum.stepwise", unsafe.Offsetof(fs.U), 12},
		{"v4l2_frmsizeenum.reserved", unsafe.Offsetof(fs.Reserved), 36},
		{"sizeof v4l2_pix_format", unsafe.Sizeof(px), 48},
		{"v4l2_pix_format.sizeimage", unsafe.Offsetof(px.Sizeimage), 20},
		{"v4l2_pix_format.flags", unsafe.Offsetof(px.Flags), 32},
		{"v4l2_pix_format.xfer_func", unsafe.Offsetof(px.XferFunc), 44},
		{"sizeof v4l2_pix_format_mplane", unsafe.Sizeof(mp), 192},
		{"v4l2_pix_format_mplane.plane_fmt", unsafe.Offsetof(mp.PlaneFmt), 20},
		{"v4l2_pix_format_mplane.num_planes", unsafe.Offsetof(mp.NumPlanes), 180},
		{"v4l2_pix_format_mplane.reserved", unsafe.Offsetof(mp.Reserved), 185},
		{"sizeof v4l2_plane_pix_format", unsafe.Sizeof(v4l2PlanePixFormat{}), 20},
		{"sizeof v4l2_requestbuffers", unsafe.Sizeof(rb), 20},
		{"v4l2_requestbuffers.capabilities", unsafe.Offsetof(rb.Capabilities), 12},
		{"v4l2_requestbuffers.flags", unsafe.Offsetof(rb.Flags), 16},
		{"v4l2_plane.m", unsafe.Offsetof(pl.M), 8},
		{"v4l2_buffer.field", unsafe.Offsetof(b.Field), 16},
		{"sizeof v4l2_event_subscription", unsafe.Sizeof(v4l2EventSubscription{}), 32},
		{"sizeof v4l2_ext_control", unsafe.Sizeof(x), 20},
		{"v4l2_ext_control.value", unsafe.Offsetof(x.Value), 12},
		{"v4l2_ext_controls.count", unsafe.Offsetof(ec.Count), 4},
		{"v4l2_ext_controls.request_fd", unsafe.Offsetof(ec.RequestFD), 12},
		{"sizeof v4l2_control", unsafe.Sizeof(v4l2Control{}), 8},
		{"sizeof v4l2_queryctrl", unsafe.Sizeof(q), 68},
		{"v4l2_queryctrl.minimum", unsafe.Offsetof(q.Minimum), 40},
		{"v4l2_queryctrl.flags", unsafe.Offsetof(q.Flags), 56},
		{"sizeof v4l2_decoder_cmd", unsafe.Sizeof(dc), 72},
		{"v4l2_decoder_cmd.stop", unsafe.Offsetof(dc.Raw), 8},
		{"sizeof v4l2_encoder_cmd", unsafe.Sizeof(v4l2EncoderCmd{}), 40},
		{"sizeof v4l2_selection", unsafe.Sizeof(s), 64},
		{"v4l2_selection.r", unsafe.Offsetof(s.R), 12},
		{"v4l2_selection.reserved", unsafe.Offsetof(s.Reserved), 28},
		{"sizeof v4l2_streamparm", unsafe.Sizeof(sp), 204},
		{"v4l2_streamparm.parm", unsafe.Offsetof(sp.Parm), 4},
		{"sizeof v4l2_outputparm", unsafe.Sizeof(op), 40},
		{"v4l2_outputparm.timeperframe", unsafe.Offsetof(op.Timeperframe), 8},
		{"VIDIOC_QUERYCAP", vidiocQuerycap, 0x80685600},
		{"VIDIOC_DECODER_CMD", vidiocDecoderCmd, 0xc0485660},
		{"VIDIOC_STREAMON", vidiocStreamon, 0x40045612},
	}
	for _, c := range common {
		if c.got != c.want {
			t.Errorf("%s = %d (%#x), want %d (%#x)", c.name, c.got, c.got, c.want, c.want)
		}
	}
	// The ioc helper agrees with the constant expressions.
	if ioc(iocRead|iocWrite, 5, unsafe.Sizeof(fm)) != vidiocSFmt || ioc(iocRead, 89, unsafe.Sizeof(ev)) != vidiocDqevent {
		t.Error("ioc() disagrees with the request constants")
	}
	// Pointer-sized union members.
	if unsafe.Sizeof(b.M) != unsafe.Sizeof(uintptr(0)) || unsafe.Sizeof(b.Timestamp) != 2*unsafe.Sizeof(uintptr(0)) {
		t.Error("long-sized fields are not pointer-sized")
	}
}
