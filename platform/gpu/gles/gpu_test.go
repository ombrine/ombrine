//go:build linux && !android && !nogpu

package gles

import (
	"encoding/binary"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"browser/platform/gpu/proto"
)

// These tests need a GPU (a DRM render node and libEGL with a hardware
// driver); they skip otherwise, or fail with GLES_REQUIRE_GPU=1. The test
// binary is not the browser: it may load the driver in-process.

var (
	gpuOnce  sync.Once
	gpuSrv   *Server
	gpuReady *proto.Ready
	gpuErr   error
)

func gpuServer(t testing.TB) (*Server, *proto.Ready) {
	t.Helper()
	nodes, _ := filepath.Glob("/dev/dri/renderD*")
	if len(nodes) == 0 {
		skipOrFail(t, "no DRM render node")
	}
	gpuOnce.Do(func() {
		gpuSrv, gpuReady, gpuErr = Init(InitOptions{DeviceHint: os.Getenv("GLES_DEVICE")})
		if gpuErr == nil {
			gpuErr = gpuSrv.Warm()
		}
	})
	if gpuErr != nil {
		skipOrFail(t, "GPU init: "+gpuErr.Error())
	}
	return gpuSrv, gpuReady
}

func skipOrFail(t testing.TB, why string) {
	t.Helper()
	if os.Getenv("GLES_REQUIRE_GPU") != "" {
		t.Fatal(why)
	}
	t.Skip(why)
}

const (
	gUp   = 8 << 20
	gDown = 16 << 20
)

// session is an in-process Serve over a SEQPACKET socketpair and an
// anonymous shared mapping.
type session struct {
	t    testing.TB
	conn *net.UnixConn
	shm  []byte
	done chan error
	tok  uint32
	rbuf []byte
}

func newSession(t testing.TB, o ServeOptions) *session {
	s, _ := gpuServer(t)
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	shm, err := syscall.Mmap(-1, 0, gUp+gDown, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED|syscall.MAP_ANON)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fds[0]), "client")
	c, err := net.FileConn(f)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	ss := &session{t: t, conn: c.(*net.UnixConn), shm: shm, done: make(chan error, 1), rbuf: make([]byte, proto.MaxReply)}
	go func() {
		ss.done <- s.Serve(fds[1], shm, gUp, gDown, o)
		syscall.Close(fds[1])
	}()
	t.Cleanup(ss.close)
	return ss
}

func (s *session) close() {
	if s.conn == nil {
		return
	}
	s.conn.Close()
	s.conn = nil
	select {
	case err := <-s.done:
		if err != nil && err != errReset {
			s.t.Errorf("Serve: %v", err)
		}
	case <-time.After(20 * time.Second):
		s.t.Errorf("Serve did not return after EOF")
	}
	syscall.Munmap(s.shm)
}

// send writes one message without waiting.
func (s *session) send(build func(e *proto.Encoder)) {
	s.t.Helper()
	var e proto.Encoder
	build(&e)
	if _, err := s.conn.Write(e.AppendBytes(nil)); err != nil {
		s.t.Fatal(err)
	}
}

// sync sends a message ending with OpReply and waits for the reply.
func (s *session) sync(build func(e *proto.Encoder)) proto.Reply {
	s.t.Helper()
	s.tok++
	tok := s.tok
	s.send(func(e *proto.Encoder) {
		build(e)
		e.Op(proto.OpReply, tok)
	})
	return s.wait(tok)
}

func (s *session) wait(tok uint32) proto.Reply {
	s.t.Helper()
	s.conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	n, err := s.conn.Read(s.rbuf)
	if err != nil {
		s.t.Fatalf("reply: %v", err)
	}
	var r proto.Reply
	if err := proto.ParseReply(s.rbuf[:n], &r); err != nil {
		s.t.Fatal(err)
	}
	if r.Token != tok {
		s.t.Fatalf("reply token %d, want %d", r.Token, tok)
	}
	return r
}

func (s *session) ok(build func(e *proto.Encoder)) proto.Reply {
	s.t.Helper()
	r := s.sync(build)
	if r.Status != proto.StatusOK {
		s.t.Fatalf("status %v at %v (GL %#x)", r.Status, r.FailedOp, r.GLError)
	}
	return r
}

// put copies data into the upload area at off and returns (off, len).
func (s *session) put(off int, data []byte) (uint32, uint32) {
	copy(s.shm[off:], data)
	return uint32(off), uint32(len(data))
}

func (s *session) pixel(off, w, x, y int) [4]byte {
	i := off + 4*(y*w+x)
	return [4]byte(s.shm[i : i+4])
}

func f32bytes(v ...float32) []byte {
	b := make([]byte, 0, 4*len(v))
	for _, f := range v {
		b = binary.LittleEndian.AppendUint32(b, math.Float32bits(f))
	}
	return b
}

func near(a, b [4]byte) bool {
	for i := range a {
		d := int(a[i]) - int(b[i])
		if d < -2 || d > 2 {
			return false
		}
	}
	return true
}

func TestGPUInit(t *testing.T) {
	_, rd := gpuServer(t)
	t.Logf("renderer %q vendor %q version %q egl %q robust=%v extensions=%d", rd.GLRenderer, rd.GLVendor, rd.GLVersion, rd.EGLVendor, rd.Robust, len(rd.Extensions))
	t.Logf("device %s; timing %v", rd.Info["egl_device"], rd.Timing)
	for k, v := range rd.Info {
		if strings.HasPrefix(k, "egl_device") || k == "egl_surfaceless" || k == "egl_version" {
			t.Logf("info %s = %s", k, v)
		}
	}
	t.Logf("limits %v", rd.Limits)
	if !rd.Robust {
		t.Fatal("context is not robust")
	}
	if isSoftware(rd.GLRenderer) {
		t.Fatalf("software renderer accepted: %q", rd.GLRenderer)
	}
	for _, k := range []string{"max_texture_size", "max_renderbuffer_size", "max_vertex_attribs", "max_combined_texture_image_units", "max_viewport_width", "uniform_buffer_offset_alignment", "max_uniform_block_size"} {
		if rd.Limits[k] <= 0 {
			t.Errorf("limit %s = %d", k, rd.Limits[k])
		}
	}
	if rd.Limits["max_texture_size"] < 2048 {
		t.Errorf("max_texture_size %d", rd.Limits["max_texture_size"])
	}
	if len(rd.Extensions) == 0 || len(rd.Extensions) > maxExtensions {
		t.Errorf("%d extensions", len(rd.Extensions))
	}
}

func TestIsSoftware(t *testing.T) {
	for r, want := range map[string]bool{
		"llvmpipe (LLVM 19.1.7, 256 bits)": true, "softpipe": true, "Google SwiftShader": true,
		"Software Rasterizer": true, "NVIDIA GeForce RTX 5060 Ti/PCIe/SSE2": false,
		"AMD Radeon RX 7800 XT (radeonsi, navi32, LLVM 19.1.7, DRM 3.61, 6.12.57)": false,
	} {
		if isSoftware(r) != want {
			t.Errorf("isSoftware(%q) = %v", r, !want)
		}
	}
}

func TestGPUClearReadback(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	const w, h = 64, 48
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha|proto.FlagDepth|proto.FlagStencil), w, h)
		e.Op(proto.OpClearColor, proto.F(0.25), proto.F(0.5), proto.F(0.75), proto.F(1))
		e.Op(proto.OpClear, glColorBufferBit)
		e.Op(proto.OpReadPixels, 0, 0, w, h, fmtRGBA, tUByte, gUp, w*h*4)
	})
	if p := s.pixel(gUp, w, 10, 10); !near(p, [4]byte{64, 128, 191, 255}) {
		t.Fatalf("pixel after clear %v", p)
	}
	// Present reads the frame, then clears the drawing buffer.
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpPresent, gUp+1<<20, w*h*4, 0)
		e.Op(proto.OpReadPixels, 0, 0, w, h, fmtRGBA, tUByte, gUp, w*h*4)
	})
	if p := s.pixel(gUp+1<<20, w, w-1, h-1); !near(p, [4]byte{64, 128, 191, 255}) {
		t.Fatalf("presented pixel %v", p)
	}
	if p := s.pixel(gUp, w, 3, 3); p != [4]byte{} {
		t.Fatalf("pixel after present %v, want cleared", p)
	}
	// preserve keeps it
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpClear, glColorBufferBit)
		e.Op(proto.OpPresent, gUp, w*h*4, uint32(proto.PresentPreserve))
		e.Op(proto.OpReadPixels, 0, 0, w, h, fmtRGBA, tUByte, gUp+1<<20, w*h*4)
	})
	if p := s.pixel(gUp+1<<20, w, 3, 3); !near(p, [4]byte{64, 128, 191, 255}) {
		t.Fatalf("preserved pixel %v", p)
	}
	// alpha:false reads back opaque
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 2, 1, 0, 8, 8)
		e.Op(proto.OpClearColor, proto.F(1), 0, 0, 0)
		e.Op(proto.OpClear, glColorBufferBit)
		e.Op(proto.OpReadPixels, 0, 0, 8, 8, fmtRGBA, tUByte, gUp, 256)
	})
	if p := s.pixel(gUp, 8, 1, 1); p != [4]byte{255, 0, 0, 255} {
		t.Fatalf("alpha:false pixel %v", p)
	}
	// the first context kept its own state
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpClear, glColorBufferBit)
		e.Op(proto.OpReadPixels, 0, 0, w, h, fmtRGBA, tUByte, gUp, w*h*4)
	})
	if p := s.pixel(gUp, w, 10, 10); !near(p, [4]byte{64, 128, 191, 255}) {
		t.Fatalf("context 1 pixel %v", p)
	}
}

const (
	triVS = `#version 300 es
layout(location=0) in vec2 a0;
uniform highp uvec4 _u[2];
out vec2 v0;
void main(){ v0 = a0*0.5+0.5; gl_Position = vec4(a0, 0.0, 1.0); }
`
	triFS = `#version 300 es
precision highp float;
uniform highp uvec4 _u[2];
uniform highp sampler2D _s0;
in vec2 v0;
layout(location=0) out vec4 o0;
void main(){ o0 = texture(_s0, v0) * uintBitsToFloat(_u[1]); }
`
)

// setupTriangle creates context 1 (64x64), a 2x2 texture, the program and
// a full-screen triangle.
func setupTriangle(s *session, flags proto.ContextFlag) {
	vo, vl := s.put(0, []byte(triVS))
	fo, fl := s.put(4096, []byte(triFS))
	bo, bl := s.put(8192, f32bytes(-1, -1, 3, -1, -1, 3))
	to, tl := s.put(12288, []byte{255, 0, 0, 255, 0, 255, 0, 255, 0, 0, 255, 255, 255, 255, 255, 255})
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(flags), 64, 64)
		e.Op(proto.OpGen, uint32(proto.KindProgram), 1)
		e.Op(proto.OpProgram, 1, vo, vl, fo, fl, 0, 0, 0, 1, 0)
		e.Op(proto.OpUseProgram, 1)
		one := proto.F(1)
		e.Op(proto.OpUniformWords, 0, 2, 0, 0, 0, 0, one, one, one, one)
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
		e.Op(proto.OpActiveTexture, 0)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 2, 2, fmtRGBA, tUByte, to, tl)
		e.Op(proto.OpTexParameteri, glTexture2D, glTextureMinFilter, glNearest)
		e.Op(proto.OpTexParameteri, glTexture2D, glTextureMagFilter, glNearest)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
		e.Op(proto.OpBindBuffer, glArrayBuffer, 1)
		e.Op(proto.OpBufferData, glArrayBuffer, bl, glStaticDraw, bo, bl)
		e.Op(proto.OpVertexAttribPointer, 0, 2, glFloat, 0, 8, 0)
		e.Op(proto.OpEnableVertexAttribArray, 0)
	})
}

func TestGPUTriangleTexture(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	setupTriangle(s, proto.FlagAlpha)
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
		e.Op(proto.OpReadPixels, 0, 0, 64, 64, fmtRGBA, tUByte, gUp, 64*64*4)
	})
	for _, c := range []struct {
		x, y int
		want [4]byte
	}{{16, 16, [4]byte{255, 0, 0, 255}}, {48, 16, [4]byte{0, 255, 0, 255}}, {16, 48, [4]byte{0, 0, 255, 255}}, {48, 48, [4]byte{255, 255, 255, 255}}} {
		if p := s.pixel(gUp, 64, c.x, c.y); p != c.want {
			t.Errorf("pixel (%d,%d) = %v, want %v", c.x, c.y, p, c.want)
		}
	}
	// uniform from shared memory: half intensity
	half := proto.F(0.5)
	uo, ul := s.put(16384, binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, half), half), half), half))
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpUniformRef, 1, 1, uo, ul)
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
		e.Op(proto.OpReadPixels, 0, 0, 64, 64, fmtRGBA, tUByte, gUp, 64*64*4)
	})
	if p := s.pixel(gUp, 64, 48, 48); !near(p, [4]byte{128, 128, 128, 128}) {
		t.Errorf("half-intensity pixel %v", p)
	}
	// elements and the antialiased default framebuffer
	io, il := s.put(20480, []byte{0, 0, 1, 0, 2, 0, 0, 0})
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 2, 2, uint32(proto.FlagAlpha|proto.FlagAntialias), 64, 64)
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 2)
		e.Op(proto.OpBindBuffer, glElementArrayBuffer, 2)
		e.Op(proto.OpBufferData, glElementArrayBuffer, il, glStaticDraw, io, il)
		e.Op(proto.OpUniformWords, 1, 1, proto.F(1), proto.F(1), proto.F(1), proto.F(1))
		e.Op(proto.OpDrawElements, glTriangles, 3, glUnsignedShort, 0, 1)
		e.Op(proto.OpReadPixels, 0, 0, 64, 64, fmtRGBA, tUByte, gUp, 64*64*4)
	})
	if p := s.pixel(gUp, 64, 16, 48); p != [4]byte{0, 0, 255, 255} {
		t.Errorf("drawElements pixel %v", p)
	}
}

func TestGPUAntialias(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	setupTriangle(s, proto.FlagAlpha|proto.FlagAntialias|proto.FlagDepth)
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
		e.Op(proto.OpReadPixels, 0, 0, 64, 64, fmtRGBA, tUByte, gUp, 64*64*4)
		e.Op(proto.OpPresent, gUp+1<<20, 64*64*4, 0)
	})
	if p := s.pixel(gUp, 64, 48, 16); p != [4]byte{0, 255, 0, 255} {
		t.Errorf("antialiased readPixels %v", p)
	}
	if p := s.pixel(gUp+1<<20, 64, 16, 48); p != [4]byte{0, 0, 255, 255} {
		t.Errorf("antialiased present %v", p)
	}
}

func TestGPUBuffers(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	data := make([]byte, 16)
	for i := range data {
		data[i] = byte(i + 1)
	}
	do, dl := s.put(0, data)
	const big = zeroCap + 12345
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha), 4, 4)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
		e.Op(proto.OpBindBuffer, glCopyReadBuffer, 1)
		e.Op(proto.OpBufferData, glCopyReadBuffer, 64, glStaticDraw, do, dl)
		e.Op(proto.OpBufferSubData, glCopyReadBuffer, 40, do, 4)
		e.Op(proto.OpGetBufferSubData, glCopyReadBuffer, 0, gUp, 64)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 2)
		e.Op(proto.OpBindBuffer, glCopyWriteBuffer, 2)
		e.Op(proto.OpBufferData, glCopyWriteBuffer, big, glStaticDraw, do, dl)
		e.Op(proto.OpCopyBufferSubData, glCopyReadBuffer, glCopyWriteBuffer, 0, big-16, 16)
		e.Op(proto.OpGetBufferSubData, glCopyWriteBuffer, big-64, gUp+64, 64)
	})
	got := s.shm[gUp : gUp+64]
	for i, b := range got {
		want := byte(0)
		switch {
		case i < 16:
			want = byte(i + 1)
		case i >= 40 && i < 44:
			want = byte(i - 40 + 1)
		}
		if b != want {
			t.Fatalf("buffer byte %d = %d, want %d (%v)", i, b, want, got)
		}
	}
	got = s.shm[gUp+64 : gUp+128]
	for i, b := range got {
		want := byte(0)
		if i >= 48 {
			want = byte(i - 48 + 1)
		}
		if b != want {
			t.Fatalf("big buffer byte %d = %d, want %d", i, b, want)
		}
	}
}

func TestGPUZeroInit(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	// poison the upload area so a missed zero fill would show
	for i := 0; i < 1<<20; i++ {
		s.shm[i] = 0x5A
	}
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha), 4, 4)
		e.Op(proto.OpGen, uint32(proto.KindFramebuffer), 1)
		e.Op(proto.OpBindFramebuffer, glFramebuffer, 1)
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpTexStorage2D, glTexture2D, 1, glRGBA8, 1500, 1500) // > zeroCap: banded fill
		e.Op(proto.OpFramebufferTexture2D, glFramebuffer, glColorAttachment0, glTexture2D, 1, 0)
		e.Op(proto.OpReadPixels, 0, 0, 1500, 4, fmtRGBA, tUByte, gUp, 1500*4*4)
		e.Op(proto.OpReadPixels, 0, 1496, 1500, 4, fmtRGBA, tUByte, gUp+1<<20, 1500*4*4)
		e.Op(proto.OpGen, uint32(proto.KindTexture), 2)
		e.Op(proto.OpBindTexture, glTexture2D, 2)
		e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 64, 64, fmtRGBA, tUByte, 0, 0)
		e.Op(proto.OpFramebufferTexture2D, glFramebuffer, glColorAttachment0, glTexture2D, 2, 0)
		e.Op(proto.OpReadPixels, 0, 0, 64, 64, fmtRGBA, tUByte, gUp+2<<20, 64*64*4)
		e.Op(proto.OpGen, uint32(proto.KindRenderbuffer), 1)
		e.Op(proto.OpBindRenderbuffer, 1)
		e.Op(proto.OpRenderbufferStorage, 0x8D7C /* RGBA8UI */, 32, 32, 0)
		e.Op(proto.OpFramebufferRenderbuffer, glFramebuffer, glColorAttachment0, 1)
		e.Op(proto.OpReadPixels, 0, 0, 32, 32, fmtRGBAInt, tUInt, gUp+3<<20, 32*32*16)
	})
	for _, r := range []struct{ off, n int }{{gUp, 1500 * 16}, {gUp + 1<<20, 1500 * 16}, {gUp + 2<<20, 64 * 64 * 4}, {gUp + 3<<20, 32 * 32 * 16}} {
		for i := 0; i < r.n; i++ {
			if s.shm[r.off+i] != 0 {
				t.Fatalf("not zero-initialised at %#x+%d: %d", r.off, i, s.shm[r.off+i])
			}
		}
	}
}

func TestGPUFramebufferBlit(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	green := []uint32{0, proto.F(1), 0, proto.F(1)}
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha), 64, 64)
		e.Op(proto.OpGen, uint32(proto.KindTexture), 1)
		e.Op(proto.OpBindTexture, glTexture2D, 1)
		e.Op(proto.OpTexStorage2D, glTexture2D, 1, glRGBA8, 32, 32)
		e.Op(proto.OpGen, uint32(proto.KindFramebuffer), 1)
		e.Op(proto.OpBindFramebuffer, glFramebuffer, 1)
		e.Op(proto.OpFramebufferTexture2D, glFramebuffer, glColorAttachment0, glTexture2D, 1, 0)
		e.Op(proto.OpClearBufferfv, glColor, 0, green[0], green[1], green[2], green[3])
		e.Op(proto.OpBindFramebuffer, glDrawFramebuffer, 0)
		e.Op(proto.OpBlitFramebuffer, 0, 0, 32, 32, 0, 0, 32, 32, glColorBufferBit, glNearest)
		e.Op(proto.OpBindFramebuffer, glFramebuffer, 0)
		e.Op(proto.OpReadPixels, 0, 0, 64, 64, fmtRGBA, tUByte, gUp, 64*64*4)
		// copyTexSubImage from the default framebuffer back into the texture
		e.Op(proto.OpCopyTexSubImage2D, glTexture2D, 0, 0, 0, 40, 40, 8, 8)
		e.Op(proto.OpBindFramebuffer, glReadFramebuffer, 1)
		e.Op(proto.OpReadPixels, 0, 0, 32, 32, fmtRGBA, tUByte, gUp+1<<20, 32*32*4)
		// deleting the bound framebuffer reverts to the default one
		e.Op(proto.OpDelete, uint32(proto.KindFramebuffer), 1)
		e.Op(proto.OpClearColor, proto.F(1), 0, 0, proto.F(1))
		e.Op(proto.OpClear, glColorBufferBit)
		e.Op(proto.OpReadPixels, 0, 0, 1, 1, fmtRGBA, tUByte, gUp+2<<20, 4)
	})
	if p := s.pixel(gUp, 64, 5, 5); p != [4]byte{0, 255, 0, 255} {
		t.Errorf("blitted pixel %v", p)
	}
	if p := s.pixel(gUp, 64, 40, 40); p != [4]byte{} {
		t.Errorf("outside blit %v", p)
	}
	if p := s.pixel(gUp+1<<20, 32, 2, 2); p != [4]byte{} {
		t.Errorf("copyTexSubImage pixel %v", p)
	}
	if p := s.pixel(gUp+1<<20, 32, 10, 10); p != [4]byte{0, 255, 0, 255} {
		t.Errorf("texture pixel %v", p)
	}
	if p := s.pixel(gUp+2<<20, 1, 0, 0); p != [4]byte{255, 0, 0, 255} {
		t.Errorf("default framebuffer after delete %v", p)
	}
}

func TestGPUTransformFeedbackAndQuery(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	vs := "#version 300 es\nlayout(location=0) in float a0;\nout float t0;\nvoid main(){ t0 = a0*2.0+1.0; gl_Position = vec4(0.0,0.0,0.0,1.0); gl_PointSize = 1.0; }\n"
	fs := "#version 300 es\nprecision highp float;\nlayout(location=0) out vec4 o0;\nvoid main(){ o0 = vec4(1.0); }\n"
	vo, vl := s.put(0, []byte(vs))
	fo, fl := s.put(4096, []byte(fs))
	to, tl := s.put(8192, []byte("t0\n"))
	ao, al := s.put(12288, f32bytes(1, 2, 3, 4))
	r := s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha), 16, 16)
		e.Op(proto.OpGen, uint32(proto.KindProgram), 1)
		e.Op(proto.OpProgram, 1, vo, vl, fo, fl, to, tl, glSeparateAttribs, 0, 0)
		e.Op(proto.OpUseProgram, 1)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 1)
		e.Op(proto.OpBindBuffer, glArrayBuffer, 1)
		e.Op(proto.OpBufferData, glArrayBuffer, al, glStaticDraw, ao, al)
		e.Op(proto.OpVertexAttribPointer, 0, 1, glFloat, 0, 4, 0)
		e.Op(proto.OpEnableVertexAttribArray, 0)
		e.Op(proto.OpGen, uint32(proto.KindBuffer), 2)
		e.Op(proto.OpBindBuffer, glTransformFeedbackBf, 2)
		e.Op(proto.OpBufferData, glTransformFeedbackBf, 16, glStaticDraw, 0, 0)
		e.Op(proto.OpGen, uint32(proto.KindTransformFeedback), 1)
		e.Op(proto.OpBindTransformFeedback, 1)
		e.Op(proto.OpBindBufferBase, glTransformFeedbackBf, 0, 2)
		e.Op(proto.OpGen, uint32(proto.KindQuery), 1)
		e.Op(proto.OpBeginQuery, glTFPrimitivesWritten, 1)
		e.Op(proto.OpBeginTransformFeedback, glPoints)
		e.Op(proto.OpDrawArrays, glPoints, 0, 4, 1)
		e.Op(proto.OpEndTransformFeedback)
		e.Op(proto.OpEndQuery, glTFPrimitivesWritten)
		e.Op(proto.OpBindTransformFeedback, 0)
		e.Op(proto.OpGetBufferSubData, glTransformFeedbackBf, 0, gUp, 16)
		e.Op(proto.OpFinish)
		e.Op(proto.OpQueryResult, 1)
		// occlusion query around a visible point
		e.Op(proto.OpGen, uint32(proto.KindQuery), 2)
		e.Op(proto.OpBeginQuery, glAnySamplesPassed, 2)
		e.Op(proto.OpDrawArrays, glPoints, 0, 1, 1)
		e.Op(proto.OpEndQuery, glAnySamplesPassed)
		e.Op(proto.OpGen, uint32(proto.KindSync), 1)
		e.Op(proto.OpFenceSync, 1)
		e.Op(proto.OpFinish)
		e.Op(proto.OpQueryResult, 2)
		e.Op(proto.OpFenceStatus, 1)
	})
	for i, want := range []float32{3, 5, 7, 9} {
		if got := math.Float32frombits(binary.LittleEndian.Uint32(s.shm[gUp+4*i:])); got != want {
			t.Errorf("TF value %d = %v, want %v", i, got, want)
		}
	}
	if len(r.Results) != 5 || r.Results[0] != 1 || r.Results[1] != 4 || r.Results[2] != 1 || r.Results[3] != 1 || r.Results[4] != 1 {
		t.Errorf("results %v, want [1 4 1 1 1]", r.Results)
	}
}

func TestGPUBadInput(t *testing.T) {
	s := newSession(t, ServeOptions{TestMode: true})
	s.ok(func(e *proto.Encoder) { e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha), 8, 8) })
	for _, c := range []struct {
		st    proto.Status
		op    proto.Op
		build func(e *proto.Encoder)
	}{
		{proto.StatusBadRef, proto.OpTexImage2D, func(e *proto.Encoder) {
			e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 64, 64, fmtRGBA, tUByte, gUp-100, 64*64*4)
		}},
		{proto.StatusBadRef, proto.OpReadPixels, func(e *proto.Encoder) { e.Op(proto.OpReadPixels, 0, 0, 8, 8, fmtRGBA, tUByte, 0, 256) }},
		{proto.StatusBadObject, proto.OpBindBuffer, func(e *proto.Encoder) { e.Op(proto.OpBindBuffer, glArrayBuffer, 42) }},
		{proto.StatusBadValue, proto.OpDrawArrays, func(e *proto.Encoder) {
			e.Op(proto.OpEnableVertexAttribArray, 3)
			e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
			e.Op(proto.OpDisableVertexAttribArray, 3)
		}},
		{proto.StatusGLError, proto.OpBindTexture, func(e *proto.Encoder) {
			e.Op(proto.OpGen, uint32(proto.KindTexture), 9)
			e.Op(proto.OpBindTexture, glTexture2D, 9)
			e.Op(proto.OpBindTexture, glTexture3D, 9) // wrong target: GL error, attributed in test mode
		}},
		{proto.StatusCompileFailed, proto.OpProgram, func(e *proto.Encoder) {
			copy(s.shm, "#version 300 es\nthis is not glsl;\n")
			e.Op(proto.OpGen, uint32(proto.KindProgram), 1)
			e.Op(proto.OpProgram, 1, 0, 34, 0, 34, 0, 0, 0, 0, 0)
		}},
	} {
		r := s.sync(c.build)
		if r.Status != c.st || r.FailedOp != c.op {
			t.Errorf("got %v at %v (GL %#x), want %v at %v", r.Status, r.FailedOp, r.GLError, c.st, c.op)
		}
	}
	// a malformed message with a trailing reply
	s.tok++
	msg := binary.LittleEndian.AppendUint32(nil, uint32(proto.OpViewport)<<16|3)
	msg = binary.LittleEndian.AppendUint32(msg, uint32(proto.OpReply)<<16|1)
	msg = binary.LittleEndian.AppendUint32(msg, s.tok)
	if _, err := s.conn.Write(msg); err != nil {
		t.Fatal(err)
	}
	if r := s.wait(s.tok); r.Status != proto.StatusBadCommand {
		t.Errorf("malformed: %v", r.Status)
	}
	// still alive
	s.ok(func(e *proto.Encoder) {
		e.Op(proto.OpContext, 1)
		e.Op(proto.OpClear, glColorBufferBit)
	})
}

// TestGPUReset runs an infinite fragment shader and expects the driver to
// reset the context and the helper to report it. It stalls the GPU for
// several seconds: run it only with GLES_RESET_TEST=1 under the lab's GPU
// stall lock.
func TestGPUReset(t *testing.T) {
	if os.Getenv("GLES_RESET_TEST") == "" {
		t.Skip("GLES_RESET_TEST not set")
	}
	var exits []int
	exitHook = func(c int) { exits = append(exits, c) }
	defer func() { exitHook = nil }()
	s := newSession(t, ServeOptions{TestMode: true})
	vs := []byte("#version 300 es\nuniform highp uvec4 _u[1];\nvoid main(){vec2 p=vec2(float((gl_VertexID<<1)&2),float(gl_VertexID&2));gl_Position=vec4(p*2.0-1.0,0.0,1.0);}\n")
	fs := []byte("#version 300 es\nprecision highp float;\nuniform highp uvec4 _u[1];\nout vec4 o;\nvoid main(){float x=0.0;while(_u[0].x>0u){x+=1.0;if(x<-1.0)break;}o=vec4(x);}\n")
	vo, vl := s.put(0, vs)
	fo, fl := s.put(4096, fs)
	start := time.Now()
	s.conn.SetReadDeadline(time.Now().Add(60 * time.Second))
	s.tok++
	tok := s.tok
	s.send(func(e *proto.Encoder) {
		e.Op(proto.OpCreateContext, 1, 2, uint32(proto.FlagAlpha), 256, 256)
		e.Op(proto.OpGen, uint32(proto.KindProgram), 1)
		e.Op(proto.OpProgram, 1, vo, vl, fo, fl, 0, 0, 0, 0, 0)
		e.Op(proto.OpUseProgram, 1)
		e.Op(proto.OpUniformWords, 0, 1, 1, 0, 0, 0)
		e.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
		e.Op(proto.OpFinish)
		e.Op(proto.OpReply, tok)
	})
	r := s.wait(tok)
	t.Logf("reply after %v: status %v reset %#x", time.Since(start), r.Status, r.Reset)
	if r.Reset == proto.ResetNone {
		t.Fatalf("no reset reported (status %v)", r.Status)
	}
	select {
	case err := <-s.done: // Serve returns errReset once the exit hook returns
		if err != errReset {
			t.Errorf("Serve returned %v, want errReset", err)
		}
		s.done <- nil
	case <-time.After(10 * time.Second):
		t.Fatal("Serve still running after the reset")
	}
	if len(exits) != 1 {
		t.Fatalf("helper did not exit after the reset: %v", exits)
	}
}

// ---------------------------------------------------------------------------
// Benchmarks

// BenchmarkGPUDraw measures helper CPU time per draw for tiny draws in
// full messages: draw only, uniform+draw, and texture bind+uniform+draw.
func BenchmarkGPUDraw(b *testing.B) {
	for _, mode := range []string{"draw", "uniform+draw", "bind+uniform+draw"} {
		b.Run(mode, func(b *testing.B) {
			s := newSession(b, ServeOptions{})
			setupTriangle(s, proto.FlagAlpha)
			// tiny triangles: one pixel at most
			bo, bl := s.put(8192, f32bytes(0, 0, 0.01, 0, 0, 0.01))
			s.ok(func(e *proto.Encoder) {
				e.Op(proto.OpGen, uint32(proto.KindTexture), 2)
				e.Op(proto.OpBindTexture, glTexture2D, 2)
				e.Op(proto.OpTexImage2D, glTexture2D, 0, glRGBA8, 2, 2, fmtRGBA, tUByte, 0, 0)
				e.Op(proto.OpBufferData, glArrayBuffer, bl, glStaticDraw, bo, bl)
			})
			var enc proto.Encoder
			enc.Op(proto.OpContext, 1)
			draws := 0
			for enc.Len() < proto.MaxMessage-256 {
				switch mode {
				case "bind+uniform+draw":
					enc.Op(proto.OpBindTexture, glTexture2D, uint32(1+draws%2))
					fallthrough
				case "uniform+draw":
					enc.Op(proto.OpUniformWords, 1, 1, proto.F(1), proto.F(float32(draws%7)/7), proto.F(1), proto.F(1))
				}
				enc.Op(proto.OpDrawArrays, glTriangles, 0, 3, 1)
				draws++
			}
			enc.Op(proto.OpReply, 1)
			msg := enc.AppendBytes(nil)
			var helperNS uint64
			b.ResetTimer()
			total := 0
			for total < b.N {
				if _, err := s.conn.Write(msg); err != nil {
					b.Fatal(err)
				}
				r := s.wait(1)
				if r.Status != proto.StatusOK {
					b.Fatalf("status %v at %v", r.Status, r.FailedOp)
				}
				helperNS += r.HelperNS
				total += draws
			}
			b.StopTimer()
			s.ok(func(e *proto.Encoder) { e.Op(proto.OpFinish) })
			b.ReportMetric(float64(helperNS)/float64(total), "helper-ns/draw")
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(total), "wall-ns/draw")
		})
	}
}

// BenchmarkSyscallN measures one GL call through purego.SyscallN against
// RegisterFunc.
func BenchmarkSyscallN(b *testing.B) {
	srv, _ := gpuServer(b)
	g := srv.g
	run := func(b *testing.B, f func()) {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if !g.makeCurrent(srv.probe) {
			b.Fatalf("makeCurrent: %#x", g.lastEGLErr)
		}
		defer g.makeCurrent(0)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			f()
		}
	}
	b.Run("glGetError/SyscallN", func(b *testing.B) { run(b, func() { g.GetError() }) })
	b.Run("glColorMask/SyscallN", func(b *testing.B) { run(b, func() { g.ColorMask(true, true, true, true) }) })
	b.Run("glClearColor/SyscallN-floats", func(b *testing.B) { run(b, func() { g.ClearColor(0, 0, 0, 0) }) })
	b.Run("glSampleCoverage/RegisterFunc", func(b *testing.B) { run(b, func() { g.SampleCoverage(proto.F(1), false) }) })
}
