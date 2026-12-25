//go:build linux

package android

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"browser/platform/internal/hostsvc"
	"browser/platform/internal/ptypes"
)

func TestParseCaptureDevices(t *testing.T) {
	items := []string{
		"audioinput", "android:mic:default", "Default\x00Mic", "", "1", "48000:1",
		"videoinput", "android:cam:1", "Front camera", "user", "1", "640x480@30,1280x720@30,bad",
		"badkind", "x", "ignored", "", "0", "",
		"videoinput", "", "empty id ignored", "", "0", "",
	}
	devs := parseCaptureDevices(items)
	if len(devs) != 2 {
		t.Fatalf("got %d devices, want 2: %+v", len(devs), devs)
	}
	if devs[0].Kind != ptypes.AudioInput || devs[0].ID != "android:mic:default" || devs[0].Label != "DefaultMic" || !devs[0].Default || devs[0].SampleRate != 48000 || devs[0].Channels != 1 {
		t.Fatalf("mic: %+v", devs[0])
	}
	if devs[1].Kind != ptypes.VideoInput || devs[1].ID != "android:cam:1" || devs[1].Facing != "user" || !devs[1].Default || len(devs[1].Formats) != 2 {
		t.Fatalf("cam: %+v", devs[1])
	}
}

func TestParseVideoFrameValidation(t *testing.T) {
	// Valid 4x4 I420 frame: Y=16, U=4, V=4 -> 24 + 24 = 48 bytes.
	buf := make([]byte, capVideoHeader+24)
	binary.LittleEndian.PutUint32(buf[0:4], 4)
	binary.LittleEndian.PutUint32(buf[4:8], 4)
	binary.LittleEndian.PutUint32(buf[8:12], 90)
	binary.LittleEndian.PutUint32(buf[12:16], capPixI420)
	rf, ok := parseVideoFrame(buf, 30)
	if !ok || rf.Format.Width != 4 || rf.Format.Height != 4 || rf.Rotation != 90 || rf.Format.Pix != ptypes.PixI420 {
		t.Fatalf("valid frame failed: ok=%v rf=%+v", ok, rf)
	}
	// Bad rotation rejected.
	binary.LittleEndian.PutUint32(buf[8:12], 45)
	if _, ok := parseVideoFrame(buf, 30); ok {
		t.Fatal("accepted invalid rotation 45")
	}
	// Truncated payload rejected.
	binary.LittleEndian.PutUint32(buf[8:12], 0)
	if _, ok := parseVideoFrame(buf[:len(buf)-1], 30); ok {
		t.Fatal("accepted truncated frame")
	}
	// Oversized dimension rejected.
	binary.LittleEndian.PutUint32(buf[0:4], capVideoMaxDim+1)
	if _, ok := parseVideoFrame(buf, 30); ok {
		t.Fatal("accepted oversized width")
	}
}

func TestCaptureSessionRoundTrip(t *testing.T) {
	exitAfterLoss = 0
	defer hostsvc.Set(nil)
	dir, err := os.MkdirTemp("", "omb-cap")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s.sock")
	token := "00112233445566778899aabbccddeeff"
	pr, pw := io.Pipe()
	go fmt.Fprintln(pw, token)
	shc := make(chan *fakeShell, 1)
	go func() {
		for i := 0; i < 500; i++ {
			c, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
			if err == nil {
				s := &fakeShell{t: t, c: c}
				s.send(sHello, new(enc).u32(ProtocolVersion).u32(37).str(token).b)
				s.recv(gHello)
				s.send(sConfig, configMsg(32, 32))
				shc <- s
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		shc <- nil
	}()
	w, err := openAt(path, pr)
	if err != nil {
		t.Fatal(err)
	}
	sh := <-shc
	defer sh.c.Close()
	bm := sh.recv(gBuffers)
	closeFDs(bm.fds)

	// Host service Capture must be installed.
	h := hostsvc.Get()
	if h == nil || h.Capture == nil {
		t.Fatal("hostsvc Capture not installed")
	}

	// 1. Devices()
	devCh := make(chan []ptypes.DeviceInfo, 1)
	go func() {
		ds, err := h.Capture.Devices()
		if err != nil {
			t.Errorf("Devices: %v", err)
		}
		devCh <- ds
	}()
	rq := sh.recv(gRequest)
	d := newDec(rq.p)
	id, kind := d.u32(), d.u32()
	if kind != reqCaptureDevices {
		t.Fatalf("req kind %d, want %d", kind, reqCaptureDevices)
	}
	sh.send(sReply, new(enc).u32(id).u32(replyOK).u32(6).
		str("videoinput").str("android:cam:0").str("Front camera").str("user").str("1").str("640x480@30").b)
	devs := <-devCh
	if len(devs) != 1 || devs[0].ID != "android:cam:0" {
		t.Fatalf("devs: %+v", devs)
	}

	// 2. RequestOSCapturePermission: denied -> ErrCaptureDenied, allowed -> nil.
	permCh := make(chan error, 1)
	go func() { permCh <- h.Capture.RequestOSCapturePermission(ptypes.VideoInput) }()
	rq = sh.recv(gRequest)
	d = newDec(rq.p)
	id, kind = d.u32(), d.u32()
	if kind != reqCapturePerm {
		t.Fatalf("req kind %d, want %d", kind, reqCapturePerm)
	}
	sh.send(sReply, new(enc).u32(id).u32(replyCancelled).u32(0).b)
	if err := <-permCh; !errors.Is(err, ptypes.ErrCaptureDenied) {
		t.Fatalf("denied perm err = %v, want ErrCaptureDenied", err)
	}

	go func() { permCh <- h.Capture.RequestOSCapturePermission(ptypes.AudioInput) }()
	rq = sh.recv(gRequest)
	d = newDec(rq.p)
	id, _ = d.u32(), d.u32()
	sh.send(sReply, new(enc).u32(id).u32(replyOK).u32(0).b)
	if err := <-permCh; err != nil {
		t.Fatalf("allowed perm err = %v", err)
	}

	// 3. OpenAudioInput: stream PCM samples (including NaN clamping) & close.
	acCh := make(chan ptypes.AudioCapture, 1)
	go func() {
		ac, err := h.Capture.OpenAudioInput(ptypes.AudioCaptureConfig{SampleRate: 48000, Channels: 1, Frames: 4, Voice: true})
		if err != nil {
			t.Errorf("OpenAudioInput: %v", err)
		}
		acCh <- ac
	}()
	rq = sh.recv(gRequest)
	d = newDec(rq.p)
	id, kind = d.u32(), d.u32()
	if kind != reqAudioCapture || len(rq.fds) != 1 {
		t.Fatalf("audio capture req kind=%d fds=%d", kind, len(rq.fds))
	}
	sh.send(sReply, new(enc).u32(id).u32(replyOK).u32(2).str("48000").str("3").b) // AEC|NS
	ac := <-acCh
	if ac == nil {
		t.Fatal("nil AudioCapture")
	}
	if !ac.Processing().EchoCancelled || !ac.Processing().NoiseSuppressed || ac.Processing().GainControlled {
		t.Fatalf("processing flags: %+v", ac.Processing())
	}
	// Send 4 float32 samples: 0.5, -0.25, NaN (->0), 2.5 (->1.0).
	audFD := rq.fds[0]
	pkt := make([]byte, capHeader+8+4*4)
	binary.LittleEndian.PutUint32(pkt[0:4], capAudioData)
	binary.LittleEndian.PutUint32(pkt[4:8], 8+4*4)
	binary.LittleEndian.PutUint64(pkt[8:16], 12345)
	binary.LittleEndian.PutUint32(pkt[16:20], math.Float32bits(0.5))
	binary.LittleEndian.PutUint32(pkt[20:24], math.Float32bits(-0.25))
	binary.LittleEndian.PutUint32(pkt[24:28], math.Float32bits(float32(math.NaN())))
	binary.LittleEndian.PutUint32(pkt[28:32], math.Float32bits(2.5))
	if _, err := syscall.Write(audFD, pkt); err != nil {
		t.Fatal(err)
	}
	got := make([]float32, 4)
	if n, err := ac.Read(got); err != nil || n != 4 {
		t.Fatalf("Read: n=%d err=%v", n, err)
	}
	if got[0] != 0.5 || got[1] != -0.25 || got[2] != 0 || got[3] != 1 {
		t.Fatalf("samples = %v", got)
	}
	ac.Close()
	syscall.Close(audFD)
	<-ac.Done()

	// 4. OpenCamera: stream packed I420 frame & receive ACK.
	vcCh := make(chan ptypes.VideoCapture, 1)
	go func() {
		vc, err := h.Capture.OpenCamera("android:cam:0", ptypes.VideoFormat{Width: 4, Height: 4, FPS: 30})
		if err != nil {
			t.Errorf("OpenCamera: %v", err)
		}
		vcCh <- vc
	}()
	rq = sh.recv(gRequest)
	d = newDec(rq.p)
	id, kind = d.u32(), d.u32()
	if kind != reqVideoCapture || len(rq.fds) != 1 {
		t.Fatalf("video capture req kind=%d fds=%d", kind, len(rq.fds))
	}
	sh.send(sReply, new(enc).u32(id).u32(replyOK).u32(3).str("4").str("4").str("30").b)
	vc := <-vcCh
	if vc == nil {
		t.Fatal("nil VideoCapture")
	}
	frameGot := make(chan int, 1)
	if err := vc.Start(func(rf *ptypes.RawFrame) {
		if rf.Format.Width == 4 && rf.Format.Height == 4 && rf.Rotation == 270 && rf.Planes[0][0] == 0x77 {
			frameGot <- 1
		}
	}); err != nil {
		t.Fatal(err)
	}
	vidFD := rq.fds[0]
	vmsg := make([]byte, capHeader+capVideoHeader+24)
	binary.LittleEndian.PutUint32(vmsg[0:4], capVideoFrame)
	binary.LittleEndian.PutUint32(vmsg[4:8], capVideoHeader+24)
	binary.LittleEndian.PutUint32(vmsg[8:12], 4)
	binary.LittleEndian.PutUint32(vmsg[12:16], 4)
	binary.LittleEndian.PutUint32(vmsg[16:20], 270)
	binary.LittleEndian.PutUint32(vmsg[20:24], capPixI420)
	vmsg[capHeader+capVideoHeader] = 0x77
	if _, err := syscall.Write(vidFD, vmsg); err != nil {
		t.Fatal(err)
	}
	select {
	case <-frameGot:
	case <-time.After(3 * time.Second):
		t.Fatal("video frame not delivered")
	}
	// Verify backpressure ACK arrived on the shell side of the socket.
	var ack [capHeader]byte
	if _, err := syscall.Read(vidFD, ack[:]); err != nil {
		t.Fatal(err)
	}
	if binary.LittleEndian.Uint32(ack[0:4]) != capVideoAck || binary.LittleEndian.Uint32(ack[4:8]) != 0 {
		t.Fatalf("bad video ack: %x", ack)
	}
	vc.Close()
	syscall.Close(vidFD)
	<-vc.Done()
	_ = w
}
