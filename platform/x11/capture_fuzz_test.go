package x11

import (
	"image"
	"io"
	"net"
	"os"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

// FuzzX11CaptureReplies feeds hostile server data to the capture code:
// modes 0-7 hand the bytes to one reply parser (GetMonitors,
// GetCursorImage + blending, GetImage + conversion for several visuals,
// GetProperty titles and window lists, QueryTree, the small fixed
// replies); mode 8 plays them as a scripted server answering every
// request of a source listing, a thumbnail and a few frame grabs of a
// window and of a monitor.
func FuzzX11CaptureReplies(f *testing.F) {
	old := replyTimeout
	replyTimeout = 100 * time.Millisecond
	f.Cleanup(func() { replyTimeout = old })
	os.Setenv("BROWSER_X11_QUIET", "1")
	f.Cleanup(func() { os.Unsetenv("BROWSER_X11_QUIET") })

	mon := make([]byte, 32+24+4)
	le.PutUint32(mon[12:], 1)
	le.PutUint16(mon[32+6:], 1)
	le.PutUint16(mon[32+12:], 640)
	le.PutUint16(mon[32+14:], 480)
	f.Add(byte(0), mon)
	cur := make([]byte, 32+16)
	le.PutUint16(cur[12:], 2)
	le.PutUint16(cur[14:], 2)
	le.PutUint32(cur[32:], 0xff00ff00)
	f.Add(byte(1), cur)
	img := make([]byte, 32+4*4*3)
	img[1] = 24
	f.Add(byte(2), img)
	prop := rep(1, 8, append(append(le.AppendUint32(nil, atomString), make([]byte, 4)...), append(le.AppendUint32(nil, 4), append(make([]byte, 12), "caf\xe9"...)...)...))
	f.Add(byte(3), prop)
	f.Add(byte(4), rep(1, 32, append(append(le.AppendUint32(nil, atomWindow), make([]byte, 4)...), append(le.AppendUint32(nil, 2), append(make([]byte, 12), u32list(5, 6)...)...)...)))
	tree := rep(1, 0, append(make([]byte, 8), 0xff, 0xff))
	f.Add(byte(5), tree)
	f.Add(byte(6), make([]byte, 44))
	f.Add(byte(7), rep(1, 0, append(le.AppendUint16(nil, 5), append(make([]byte, 22), "DP-1\xff"...)...)))
	// Scripted server: chunk kinds 0 reply, 1 error, 2 raw bytes, 3 hang up.
	f.Add(byte(8), []byte{0, 3, 1, 140, 0, 0, 0, 1, 1, 3, 2, 32, 22, 0, 0, 0, 0, 2, 3})
	f.Add(byte(8), append([]byte{0, 1, 1, 141, 0, 0, 0, 0, 0, 255}, make([]byte, 64)...))

	f.Fuzz(func(t *testing.T, mode byte, data []byte) {
		fuzzcheck.Run(t, func() {
			switch mode % 9 {
			case 0:
				mons, err := parseMonitors(data)
				if err == nil && len(mons) > capMaxMonitors {
					t.Fatalf("%d monitors", len(mons))
				}
				for _, m := range mons {
					if m.rect.Empty() {
						t.Fatalf("empty monitor kept: %v", m.rect)
					}
				}
			case 1:
				c, err := parseCursorImage(data)
				if err != nil {
					return
				}
				if c.w > maxCapCursorSide || c.h > maxCapCursorSide || len(c.pix) != 4*c.w*c.h {
					t.Fatalf("cursor %dx%d with %d bytes", c.w, c.h, len(c.pix))
				}
				frame := make([]byte, 4*64*48)
				blendCursor(frame, 64, 48, &c, c.x-c.xhot, c.y-c.yhot)
				blendCursor(frame, 64, 48, &c, -c.xhot, -c.yhot)
			case 2:
				w := 1 + int(len(data)%7)
				for _, v := range []struct {
					depth, bpp byte
					msb        bool
					r, g, b    uint32
				}{{24, 32, false, 0xff0000, 0xff00, 0xff}, {24, 32, true, 0xff0000, 0xff00, 0xff},
					{32, 32, false, 0xff0000, 0xff00, 0xff}, {24, 24, true, 0xff, 0xff00, 0xff0000}} {
					pf, err := newPixfmt(v.depth, VisualType{Class: visualTrueColor, RedMask: v.r, GreenMask: v.g, BlueMask: v.b},
						[]Format{{Depth: v.depth, BitsPerPixel: v.bpp, ScanlinePad: 32}}, v.msb)
					if err != nil {
						t.Fatal(err)
					}
					stride := pf.stride(w)
					h := max(1, (len(data)-32)/stride)
					if px, err := capImageReply(data, v.depth, stride, h); err == nil {
						dst := make([]byte, 4*w*h)
						pf.toBGRA(dst, px, stride, w, h)
					}
				}
			case 3:
				title := capTitle(data, data, 300)
				if len(title) > ptypes.MaxDeviceLabel {
					t.Fatalf("title of %d bytes", len(title))
				}
			case 4:
				if _, format, v, err := parsePropertyReply(data); err == nil {
					if l := parseWindowList(format, v, maxCapClientList); len(l) > maxCapClientList {
						t.Fatalf("%d windows", len(l))
					}
				}
			case 5:
				if kids, err := parseQueryTree(data); err == nil && len(kids) > maxCapTreeChildren {
					t.Fatalf("%d children", len(kids))
				}
			case 6:
				parseWinAttrs(data)
				parseGeometry(data)
				parseTranslate(data)
			case 7:
				if n := parseAtomName(data); len(n) > 3*maxCapAtomName {
					t.Fatalf("atom name of %d bytes", len(n))
				}
			case 8:
				fuzzCaptureStream(t, data)
			}
		}, mode, data)
	})
}

// fuzzCaptureStream runs source listing and grabs against a server that
// answers each request with the next chunk of data.
func fuzzCaptureStream(t *testing.T, data []byte) {
	cli, srv := net.Pipe()
	srvDone := make(chan struct{})
	go func() {
		defer close(srvDone)
		defer srv.Close()
		hdr := make([]byte, 12)
		if _, err := io.ReadFull(srv, hdr); err != nil {
			return
		}
		body := buildSetup()
		reply := []byte{1, 0, 11, 0, 0, 0, 0, 0}
		le.PutUint16(reply[6:], uint16(len(body)/4))
		if _, err := srv.Write(append(reply, body...)); err != nil {
			return
		}
		var seq uint16
		next := func(n int) []byte {
			n = min(n, len(data))
			b := data[:n]
			data = data[n:]
			return b
		}
		for len(data) > 0 {
			if _, err := readReq(srv); err != nil {
				return
			}
			seq++
			kind := next(1)
			if len(kind) == 0 {
				return
			}
			switch kind[0] % 4 {
			case 0: // a reply: byte 1, then n*4 extra bytes, the rest from data
				hd := next(2)
				if len(hd) < 2 {
					return
				}
				extra := int(hd[1]) * 4
				r := make([]byte, 32+extra)
				r[0], r[1] = 1, hd[0]
				le.PutUint16(r[2:], seq)
				le.PutUint32(r[4:], uint32(extra/4))
				copy(r[8:], next(24+extra))
				if _, err := srv.Write(r); err != nil {
					return
				}
			case 1: // an error
				code := next(1)
				if len(code) == 0 {
					return
				}
				e := make([]byte, 32)
				e[1] = code[0]
				le.PutUint16(e[2:], seq)
				if _, err := srv.Write(e); err != nil {
					return
				}
			case 2: // raw bytes (events, garbage), then an empty reply
				n := next(1)
				if len(n) == 0 {
					return
				}
				if _, err := srv.Write(next(int(n[0]))); err != nil {
					return
				}
				r := make([]byte, 32)
				r[0] = 1
				le.PutUint16(r[2:], seq)
				if _, err := srv.Write(r); err != nil {
					return
				}
			case 3:
				return
			}
		}
	}()
	c, err := newConn(cli, "", nil, 0)
	if err != nil {
		t.Fatalf("setup: %v", err)
	}
	c.logf = func(string, ...any) {}
	defer func() { c.close(); <-srvDone }()
	srcs, _ := capSources(c, nil, &capOwner{pid: 7, host: "h"})
	if len(srcs) > ptypes.MaxDisplaySources {
		t.Fatalf("%d sources", len(srcs))
	}
	for _, s := range srcs {
		if len(s.Title) > ptypes.MaxDeviceLabel {
			t.Fatalf("title of %d bytes", len(s.Title))
		}
	}
	for _, src := range []capSource{{kind: ptypes.DisplayWindow, win: 0x400001}, {kind: ptypes.DisplayMonitor, monitor: -1}} {
		ss, err := newCapSession(c, src, true, true)
		if err != nil {
			continue
		}
		for i := 0; i < 3 && !c.isClosed(); i++ {
			ok, err := ss.grab()
			if err != nil {
				break
			}
			if ok && (ss.fw > ptypes.MaxVideoDimension || ss.fh > ptypes.MaxVideoDimension || len(ss.buf) < 4*ss.fw*ss.fh) {
				t.Fatalf("frame %dx%d in %d bytes", ss.fw, ss.fh, len(ss.buf))
			}
		}
		if ss.fw > 0 {
			scaleBGRAToRGBA(ss.buf, ss.fw, ss.fh, image.Pt(64, 64))
		}
		ss.release()
	}
}
