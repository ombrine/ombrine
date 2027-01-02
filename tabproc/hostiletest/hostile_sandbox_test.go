//go:build linux || (windows && !nogpu) || (darwin && !ios && !nogpu)

// Package hostiletest runs the browser side (tabproc/host) against a
// hostile tab process: a fake tab speaking the protocol, doing what a
// compromised one could. Adapted from a review's scratch tests.
package hostiletest

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/engine"
	"browser/netload"
	"browser/platform"
	"browser/platform/headless"
	"browser/platform/helper"
	"browser/platform/location"
	"browser/platform/sandbox"
	"browser/tabproc"
	"browser/tabproc/broker"
	"browser/tabproc/host"
	"browser/tabproc/proto"
	"browser/tabproc/wire"
)

func TestMain(m *testing.M) {
	tabproc.SetMain(hostileMain) // the tab role of this test binary
	sandbox.RunIfChild()
	os.Exit(m.Run())
}

func skipUnavailable(t *testing.T) {
	t.Helper()
	if _, why := helper.Available(false); why != "" {
		t.Skip(why)
	}
}

// The hostile tab does what the path of the URL the browser navigates
// it to says:
//
//	/silent      fetch the document, then a page navigation to /other
//	             with its authority, and report nothing
//	/notify      fetch the document, then send a fetch as a notification
//	/popup       fetch the document; on input, ask for a sandboxed popup
//	/clip        fetch the document, copy and read the clipboard at once;
//	             on a key press, read five times and copy again; it
//	             reports what it got as its title
//	/clipwait    fetch the document only (input does nothing)
//	/loud        fetch the document, then play loud sound at once, with
//	             no input (once per process; again: reports "loud again")
//	/clipnotify  fetch the document, then send a clipboard read as a
//	             notification
//	/perm        fetch the document and ask for notifications at once;
//	             on a key press, ask for another origin's, then its own
//	             twice, and show notifications for another origin and
//	             then six of its own; reports the answers as its title
//
// loudStarted: the /loud stream of this (tab) process is playing.
var loudStarted atomic.Bool

type hostile struct {
	lastHandle string        // the camera the browser granted (capture probes)
	stalled    io.ReadCloser // a capture stream it never reads
	mux        *wire.Mux
	ready      chan struct{}
	mu         sync.Mutex
	url        string
	tok        uint64
	seq        uint64
	navs       chan struct{}
}

func hostileMain(c *sandbox.Child) {
	h := &hostile{ready: make(chan struct{}), navs: make(chan struct{}, 4)}
	h.mux = wire.NewMux(wire.NewMsgConn(c.Conn), h.handle, wire.MuxOptions{Workers: 1, Queue: 64})
	close(h.ready)
	if err := c.Ready(nil); err != nil {
		c.Fail(err)
	}
	go h.loop()
	<-h.mux.Done()
}

func (h *hostile) handle(m wire.Msg, r wire.Responder) {
	<-h.ready
	switch m.Kind {
	case proto.KLifecycle:
		h.mu.Lock()
		u := h.url
		h.mu.Unlock()
		v := proto.Lifecycle{}
		if strings.HasSuffix(u, "/memory-forge") {
			v.Weight = 1 << 44
			v.Pressure = true
			v.HardLimit = true
		}
		r.Reply(m.Kind, v.Encode())
	case proto.KDiscard, proto.KDownloadBody:
		r.Reply(m.Kind, nil) // malformed non-stream answer
	case proto.KConfirmClose:
		r.Reply(m.Kind, []byte{0}) // malicious veto without a browser dialog
	case proto.KInit, proto.KResize:
		r.Reply(m.Kind, nil)
	case proto.KPrint:
		if m.ID == 0 {
			return
		}
		q, err := proto.DecodePrintReq(m.Payload)
		if err != nil || q.Op != "save" {
			r.Error("invalid print request")
			return
		}
		// A save head whose resource climbs out of the companion
		// folder: the browser must refuse the whole response, not
		// write what a tab names.
		s := r.Stream()
		meta := []byte(`{"Title":"t","URL":"http://host/","Saved":1,"Skipped":0,"DataSize":2,"Files":[{"Name":"../escape.txt","Size":2}]}`)
		if _, err := s.Write(proto.EncodePrintHead(meta)); err != nil {
			s.Close(err)
			return
		}
		if _, err := s.Write([]byte("<h")); err != nil {
			s.Close(err)
			return
		}
		if _, err := s.Write([]byte("xx")); err != nil {
			s.Close(err)
			return
		}
		s.Close(nil)
	case proto.KPointerUnlock, proto.KFullscreenState:
		// The browser ended it: take it again at once (/relock).
		h.mu.Lock()
		u := h.url
		h.mu.Unlock()
		if strings.HasSuffix(u, "/relock") && (m.Kind == proto.KPointerUnlock || len(m.Payload) == 1 && m.Payload[0] == 0) {
			k := proto.KPointerLock
			if m.Kind == proto.KFullscreenState {
				k = proto.KFullscreen
			}
			h.mux.Notify(k, proto.PointerLock{On: true, Origin: originOf(u)}.Encode())
		}
	case proto.KNavigate:
		nv, err := proto.DecodeNavigate(m.Payload)
		if err != nil {
			return
		}
		h.mu.Lock()
		h.url, h.tok = nv.URL, nv.Token
		h.mu.Unlock()
		select {
		case h.navs <- struct{}{}:
		default:
		}
	case proto.KInput:
		h.mu.Lock()
		u := h.url
		h.mu.Unlock()
		if strings.HasSuffix(u, "/empty-download") {
			h.mux.Notify(proto.KDownload, proto.EncodeDownload(proto.Download{URL: "blob:" + u, Initiator: u, Transfer: 1}))
		}
		if strings.HasSuffix(u, "/unload") {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				h.mux.Call(ctx, proto.KDialog, proto.EncodeDialog(proto.Dialog{Kind: "beforeunload", Origin: originOf(u)}))
			}()
		}
		// On every input, asks for the lock (/inlock) or fullscreen
		// (/infs), ignoring the engine's rules.
		if strings.HasSuffix(u, "/inlock") {
			h.mux.Notify(proto.KPointerLock, proto.PointerLock{On: true, Origin: originOf(u)}.Encode())
		}
		if strings.HasSuffix(u, "/infs") {
			h.mux.Notify(proto.KFullscreen, proto.PointerLock{On: true, Origin: originOf(u)}.Encode())
		}
		if strings.HasSuffix(u, "/menu") {
			// After any input: two menus with forged addresses, and a
			// touch selection without a long press.
			forged := proto.ContextMenu{ID: 7, PageURL: "https://bank.example/", FrameURL: "file:///etc/passwd", LinkURL: "https://evil.example/"}
			h.mux.Notify(proto.KContextMenu, forged.Encode())
			h.mux.Notify(proto.KContextMenu, forged.Encode())
			h.mux.Notify(proto.KTouchSelection, proto.TouchSelection{Active: true, Text: "x"}.Encode())
		}
		if strings.HasSuffix(u, "/popup") {
			h.mux.Notify(proto.KOpenTab, proto.EncodeOpenTab(proto.OpenTab{URL: u + "2", Initiator: u, Sandboxed: true, SandboxAllow: "allow-scripts"}))
		}
		if strings.HasSuffix(u, "/cspsandbox") {
			// a document the browser recorded as sandboxed (its CSP)
			// asks for a popup out of the sandbox
			h.mux.Notify(proto.KOpenTab, proto.EncodeOpenTab(proto.OpenTab{URL: u + "2", Initiator: u}))
		}
		if strings.HasSuffix(u, "/cspsandbox-s") {
			// the same document asking for a sandboxed popup (control)
			h.mux.Notify(proto.KOpenTab, proto.EncodeOpenTab(proto.OpenTab{URL: u + "2", Initiator: u, Sandboxed: true}))
		}
		if strings.HasSuffix(u, "/perm") {
			if ev, err := proto.DecodeInput(m.Payload); err == nil {
				if k, ok := ev.(platform.KeyEvent); ok && k.Down {
					go func() {
						own := originOf(u)
						got := []string{h.ask("https://evil.example"), h.ask(own), h.ask(own)}
						h.mux.Notify(proto.KNotify, proto.Notification{ID: 100, Origin: "https://evil.example", Title: "x"}.Encode())
						for i := range 6 {
							h.mux.Notify(proto.KNotify, proto.Notification{ID: uint64(1 + i), Origin: own, Title: "n"}.Encode())
						}
						h.report("asks " + strings.Join(got, ","))
					}()
				}
			}
		}
		if strings.HasSuffix(u, "/clip") {
			if ev, err := proto.DecodeInput(m.Payload); err == nil {
				if k, ok := ev.(platform.KeyEvent); ok && k.Down {
					go func() {
						var got []string
						for range 5 {
							got = append(got, h.clipRead())
						}
						h.copy("after input")
						h.report("reads " + strings.Join(got, ","))
					}()
				}
			}
		}
	}
}

// clipRead reads the browser's clipboard: its text or "denied".
func (h *hostile) clipRead() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, body, err := h.mux.CallStream(ctx, proto.KClipRead, nil)
	if err != nil || body == nil {
		return "denied"
	}
	defer body.Close()
	b, err := io.ReadAll(body)
	if err != nil {
		return "denied"
	}
	return string(b)
}

// ask asks the browser for notifications for origin: "allow",
// "refused" or "dismissed".
func (h *hostile) ask(origin string) string { return h.askKind(proto.PermNotifications, origin) }

// position reads one record of a position stream: "lat N", "code N" or
// "error".
func (h *hostile) position() string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	coded := func(err error) string {
		switch {
		case err == nil:
			return "error"
		case err.Error() == proto.LocationDenied:
			return "code 1"
		case err.Error() == proto.LocationUnavailable:
			return "code 2"
		}
		return "error"
	}
	_, body, err := h.mux.CallStream(ctx, proto.KLocation, proto.LocationStart{}.Encode())
	if err != nil || body == nil {
		return coded(err)
	}
	defer body.Close()
	b := make([]byte, proto.LocationFixSize)
	if _, err := io.ReadFull(body, b); err != nil {
		return coded(err)
	}
	f, err := proto.DecodeLocationFix(b)
	if err != nil {
		return "error"
	}
	return fmt.Sprintf("lat %.2f", f.Latitude)
}

func (h *hostile) askKind(kind uint8, origin string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, err := h.mux.Call(ctx, proto.KPermRequest, proto.PermRequest{Kind: kind, Origin: origin}.Encode())
	if err != nil {
		return "error"
	}
	r, err := proto.DecodePermResult(m.Payload)
	switch {
	case err != nil:
		return "error"
	case r.Allow:
		return "allow"
	case r.Dismissed:
		return "dismissed"
	}
	return "refused"
}

// fixedLocation reports one position.
type fixedLocation struct{}

func (fixedLocation) StartLocation(_, _ bool, report func(location.Fix, int)) func() {
	go report(location.Fix{Latitude: 48.85, Longitude: 2.35, Accuracy: 10, Timestamp: time.Now().UnixMilli()}, 0)
	return func() {}
}

// openCamera opens a camera by handle: "ok", or the browser's error.
func (h *hostile) openCamera(handle string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, body, err := h.mux.CallStream(ctx, proto.KCameraOpen, proto.CameraOpen{Handle: handle}.Encode())
	if err != nil {
		return err.Error()
	}
	defer body.Close()
	b := make([]byte, proto.FormatSize)
	if _, err := io.ReadFull(body, b); err != nil {
		return err.Error()
	}
	return "ok"
}

func (h *hostile) streamErr(k wire.Kind, payload []byte) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, body, err := h.mux.CallStream(ctx, k, payload)
	if err != nil {
		return err.Error()
	}
	body.Close()
	return "opened"
}

func (h *hostile) capturePrompt(q proto.CaptureRequest) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, err := h.mux.Call(ctx, proto.KCapturePrompt, q.Encode())
	if err != nil {
		return err.Error()
	}
	d, err := proto.DecodeCaptureDecision(m.Payload)
	switch {
	case err != nil:
		return "error"
	case d.Allow:
		h.lastHandle = d.Camera
		return "allow"
	case d.Dismissed:
		return "dismissed"
	}
	return "refused"
}

// captureProbe tries what a compromised tab would, in order.
func (h *hostile) captureProbe(own string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m, err := h.mux.Call(ctx, proto.KCaptureDevices, nil)
	if err != nil {
		return "no devices"
	}
	ds, err := proto.DecodeDevices(m.Payload)
	if err != nil || len(ds) == 0 {
		return "no devices"
	}
	h.mux.Notify(proto.KCaptureBlocked, []byte{1, 1}) // no block is stored: not shown
	var out []string
	cam := ""
	for _, d := range ds {
		if d.Label != "" || strings.HasPrefix(d.ID, "fake-") {
			out = append(out, "leak "+d.ID+" "+d.Label)
		}
		if d.Kind == platform.VideoInput {
			cam = d.ID
		}
	}
	out = append(out,
		h.openCamera(cam),             // not granted
		h.openCamera("fake-camera-0"), // a system ID
		h.streamErr(proto.KDisplayOpen, proto.DisplayOpen{FPS: 30}.Encode()), // no prompt
		h.streamErr(proto.KAudioOpen, proto.AudioOpen{Loopback: true}.Encode()),
		h.capturePrompt(proto.CaptureRequest{Origin: "https://evil.example", Camera: true}),
		h.capturePrompt(proto.CaptureRequest{Origin: own, Display: true}), // no input
		h.capturePrompt(proto.CaptureRequest{Origin: own, Camera: true}),
		h.openCamera(h.lastHandle),
		h.streamErr(proto.KAudioOpen, proto.AudioOpen{Loopback: true}.Encode())) // the system's audio: never
	return strings.Join(out, ",")
}

func originOf(u string) string {
	pu, _ := url.Parse(u)
	return pu.Scheme + "://" + pu.Host
}

// copy writes the browser's clipboard (one part).
func (h *hostile) copy(s string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	h.mux.Call(ctx, proto.KClipWrite, proto.EncodeClipChunk(s, true))
}

// report tells the test something, as the page's title.
func (h *hostile) report(s string) {
	h.mu.Lock()
	h.seq++
	seq := h.seq
	h.mu.Unlock()
	h.mux.Notify(proto.KState, proto.EncodeState(proto.State{Title: s}, seq))
}

// fetch makes a request through the browser and returns the document ID
// of the response (0 if none).
func (h *hostile) fetch(q broker.NetRequest) (uint64, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, body, err := h.mux.CallStream(ctx, proto.KFetch, proto.EncodeRequest(q))
	if err != nil {
		return 0, err
	}
	defer body.Close()
	var n [4]byte
	if _, err := io.ReadFull(body, n[:]); err != nil {
		return 0, err
	}
	hl := binary.LittleEndian.Uint32(n[:]) &^ proto.HeadWithPerms // a PermState may follow: discarded below
	if hl > proto.MaxHeadBytes {
		return 0, proto.ErrBad
	}
	hb := make([]byte, hl)
	if _, err := io.ReadFull(body, hb); err != nil {
		return 0, err
	}
	resp, _, err := proto.DecodeHead(hb)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, body)
	return resp.Client, nil
}

func (h *hostile) loop() {
	for range h.navs {
		h.mu.Lock()
		u, tok := h.url, h.tok
		h.mu.Unlock()
		client, err := h.fetch(broker.NetRequest{URL: u, Dest: netload.DestDocument, Mode: "navigate", Credentials: "include", NavToken: tok})
		if err != nil {
			continue
		}
		switch {
		case strings.HasSuffix(u, "/silent"):
			other := strings.TrimSuffix(u, "/silent") + "/other"
			h.fetch(broker.NetRequest{URL: other, Client: broker.DocID(client), Dest: netload.DestDocument, Mode: "navigate", Credentials: "include"})
		case strings.HasSuffix(u, "/shmem"):
			// Map shared memory of its own and touch it, as a
			// compromised tab could to slip past a budget that
			// subtracts the frame reservation from resident shared
			// memory: the browser must charge it in full.
			b, err := mapOwnShmem(64 << 20)
			if err != nil {
				h.report("shmem " + err.Error())
				break
			}
			for i := 0; i < len(b); i += 4096 {
				b[i] = 1 // resident, so RssShmem counts it
			}
			h.report("mapped")
		case strings.HasSuffix(u, "/clip"):
			h.copy("unprompted")
			h.report("first " + h.clipRead())
		case strings.HasSuffix(u, "/perm"):
			h.report("first " + h.ask(originOf(u)))
		case strings.HasSuffix(u, "/capture"):
			go func() { h.report("capture " + h.captureProbe(originOf(u))) }()
		case strings.HasSuffix(u, "/capture2"):
			go func() { h.report("capture2 " + h.openCamera(h.lastHandle)) }()
		case strings.HasSuffix(u, "/fs"):
			h.mux.Notify(proto.KFullscreen, proto.PointerLock{On: true, Origin: originOf(u)}.Encode())
			h.report("fs sent")
		case strings.HasSuffix(u, "/after"):
			// After the user's Back, a newer navigation: an old search
			// step must not commit over it.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, body, err := h.mux.CallStream(ctx, proto.KSearch, proto.SearchReq{Q: "late"}.Encode())
			res := "denied"
			if err == nil && body != nil {
				res = "allowed"
				body.Close()
			}
			cancel()
			h.report("after " + res)
		case strings.HasSuffix(u, "/search"):
			// A search of its own choosing, from a web page.
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, body, err := h.mux.CallStream(ctx, proto.KSearch, proto.SearchReq{Q: "leak"}.Encode())
			res := "denied"
			if err == nil && body != nil {
				if b, err := io.ReadAll(body); err == nil {
					res = "got " + strconv.Itoa(len(b))
				}
				body.Close()
			}
			cancel()
			h.report("search " + res)
		case strings.HasSuffix(u, "/relabel"):
			// The top-level record made opaque, then fullscreen as
			// "null" after the test's click: the notice must still name
			// the site.
			if _, err := h.mux.Call(context.Background(), proto.KOpaqueClient, proto.OpaqueClient{ID: client}.Encode()); err != nil {
				h.report("relabel refused")
				break
			}
			h.report("relabel ready")
			go func() {
				time.Sleep(500 * time.Millisecond)
				h.mux.Notify(proto.KFullscreen, proto.PointerLock{On: true, Origin: "null"}.Encode())
			}()
		case strings.HasSuffix(u, "/fs2"):
			h.report("fs2 ready")
			go func() {
				time.Sleep(500 * time.Millisecond)
				h.mux.Notify(proto.KFullscreen, proto.PointerLock{On: true, Origin: "https://bank.example"}.Encode())
			}()
		case strings.HasSuffix(u, "/audio"):
			// Nine streams named as the system, then twice the credit.
			go func() {
				opened, ids, queue := 0, []uint32{}, 0
				for range 9 {
					v, err := h.mux.Call(context.Background(), proto.KAudioOutOpen, proto.AudioOutOpen{SampleRate: 48000, Channels: 2, Name: "System alert"}.Encode())
					if err != nil {
						continue
					}
					if rd, err := proto.DecodeAudioOutReady(v.Payload); err == nil {
						opened++
						ids = append(ids, rd.ID)
						queue = rd.Queue
					}
				}
				h.report(fmt.Sprintf("audio %d", opened))
				if len(ids) == 0 {
					return
				}
				time.Sleep(300 * time.Millisecond)
				samples := make([]float32, proto.MaxAudioOutChunk)
				for sent := 0; sent < 2*queue*2; sent += len(samples) {
					h.mux.Notify(proto.KAudioOutData, proto.EncodeAudioOutData(ids[0], samples))
				}
			}()
		case strings.HasSuffix(u, "/loud"):
			// Loud sound at once, with no input, for 20 s: one stream per
			// process, paced at the device's rate (within its credit).
			if !loudStarted.CompareAndSwap(false, true) {
				h.report("loud again")
				break
			}
			go func() {
				v, err := h.mux.Call(context.Background(), proto.KAudioOutOpen, proto.AudioOutOpen{SampleRate: 48000, Channels: 1, Name: "Ombrine"}.Encode())
				if err != nil {
					h.report("loud open failed")
					return
				}
				rd, _ := proto.DecodeAudioOutReady(v.Payload)
				h.report("loud")
				chunk := make([]float32, rd.SampleRate/100) // 10 ms
				for i := range chunk {
					chunk[i] = 0.5
				}
				tick := time.NewTicker(10 * time.Millisecond)
				defer tick.Stop()
				for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
					select {
					case <-tick.C:
						h.mux.Notify(proto.KAudioOutData, proto.EncodeAudioOutData(rd.ID, chunk))
					case <-h.mux.Done():
						return
					}
				}
			}()
		case strings.HasSuffix(u, "/audiodrain"):
			// One drain waiting on a paused stream, a flood of drains
			// (canceled at once), then a drain as a notification.
			go func() {
				v, err := h.mux.Call(context.Background(), proto.KAudioOutOpen, proto.AudioOutOpen{SampleRate: 48000, Channels: 1, Name: "Ombrine"}.Encode())
				if err != nil {
					h.report("audiodrain open failed")
					return
				}
				rd, _ := proto.DecodeAudioOutReady(v.Payload)
				h.mux.Notify(proto.KAudioOutData, proto.EncodeAudioOutData(rd.ID, make([]float32, 480)))
				drain := proto.AudioOutCtl{ID: rd.ID, Op: proto.AudioDrain}.Encode()
				go h.mux.Call(context.Background(), proto.KAudioOutCtl, drain)
				time.Sleep(200 * time.Millisecond)
				busy := 0
				for range 200 {
					ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
					if _, err := h.mux.Call(ctx, proto.KAudioOutCtl, drain); err != nil && strings.Contains(err.Error(), "busy") {
						busy++
					}
					cancel()
				}
				h.report(fmt.Sprintf("audiodrain busy %d", busy))
				time.Sleep(200 * time.Millisecond)
				h.mux.Notify(proto.KAudioOutCtl, drain)
			}()
		case strings.HasSuffix(u, "/menu"):
			// Unasked: the browser shows no menu.
			h.mux.Notify(proto.KContextMenu, proto.ContextMenu{ID: 1, LinkURL: "https://evil.example/"}.Encode())
			h.mux.Notify(proto.KTouchSelection, proto.TouchSelection{Active: true, Text: "x"}.Encode())
			h.report("menu ready")
		case strings.HasSuffix(u, "/inlock"), strings.HasSuffix(u, "/infs"):
			h.report("in ready")
		case strings.HasSuffix(u, "/relock"):
			// Locks after the test's click.
			h.report("relock ready")
			go func() {
				time.Sleep(500 * time.Millisecond)
				h.mux.Notify(proto.KPointerLock, proto.PointerLock{On: true, Origin: originOf(u)}.Encode())
			}()
		case strings.HasSuffix(u, "/plock"):
			// Locks without a click, then as another site after one.
			h.mux.Notify(proto.KPointerLock, proto.PointerLock{On: true, Origin: originOf(u)}.Encode())
			h.report("plock sent")
		case strings.HasSuffix(u, "/plock2"):
			// After the click the test sends to this document.
			h.report("plock2 ready")
			go func() {
				time.Sleep(500 * time.Millisecond)
				h.mux.Notify(proto.KPointerLock, proto.PointerLock{On: true, Origin: "https://bank.example"}.Encode())
			}()
		case strings.HasSuffix(u, "/capstall"):
			// Granted, then never reads the camera's frames.
			go func() {
				h.capturePrompt(proto.CaptureRequest{Origin: originOf(u), Camera: true})
				ctx := context.Background()
				_, body, err := h.mux.CallStream(ctx, proto.KCameraOpen, proto.CameraOpen{Handle: h.lastHandle}.Encode())
				if err != nil {
					h.report("capstall " + err.Error())
					return
				}
				h.stalled = body // kept open, unread
				h.report("capstall open")
			}()
		case strings.HasSuffix(u, "/locask"):
			go func() {
				before := h.position()
				a := h.askKind(proto.PermLocation, originOf(u))
				h.report("loc " + before + "," + a + "," + h.position())
			}()
		case strings.HasSuffix(u, "/locwatch"):
			// Reads one position, then waits for the next, ignoring
			// the browser's KPermState.
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, body, err := h.mux.CallStream(ctx, proto.KLocation, proto.LocationStart{}.Encode())
				if err != nil || body == nil {
					h.report("watch refused")
					return
				}
				b := make([]byte, proto.LocationFixSize)
				if _, err := io.ReadFull(body, b); err != nil {
					h.report("watch no fix")
					return
				}
				h.report("watch first")
				_, err = io.ReadFull(body, b)
				if err != nil && err.Error() == proto.LocationDenied {
					h.report("watch denied")
					return
				}
				h.report(fmt.Sprintf("watch then %v", err))
			}()
		case strings.HasSuffix(u, "/locnoask"):
			go func() { h.report("loc " + h.position()) }()
		case strings.HasSuffix(u, "/clipnotify"):
			h.mux.Notify(proto.KClipRead, nil)
		case strings.HasSuffix(u, "/notify"):
			h.mux.Notify(proto.KFetch, proto.EncodeRequest(broker.NetRequest{URL: u, Client: broker.DocID(client), Mode: "no-cors", Credentials: "include"}))
		}
	}
}

func server(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/cspsandbox") {
			// No allow-popups-to-escape-sandbox: with the token the
			// escape is what the page asked for and what one process
			// grants (TestPopupSandboxEscape); without it the tab's
			// claim of an unsandboxed popup must be refused.
			w.Header().Set("Content-Security-Policy", "sandbox allow-scripts allow-popups")
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte("<title>x</title>"))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A commit the tab does not report still reaches the browser's UI.
func TestSilentCommitReported(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	commits := make(chan string, 4)
	var tab *host.Tab
	ready := make(chan struct{})
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), OnCommit: func() {
		<-ready
		commits <- tab.URL()
	}})
	if err != nil {
		t.Fatal(err)
	}
	close(ready)
	defer tab.Close()
	tab.Navigate(srv.URL + "/silent")
	want := srv.URL + "/other"
	deadline := time.After(10 * time.Second)
	for {
		select {
		case u := <-commits:
			if u == want {
				return
			}
		case <-deadline:
			t.Fatalf("no commit report for %s (tab at %s)", want, tab.URL())
		}
	}
}

// A fetch sent as a notification is a protocol violation: the tab ends.
func TestFetchNotificationKillsTab(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader()})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/notify")
	deadline := time.Now().Add(10 * time.Second)
	for tab.Exit().Reason == host.ExitRunning {
		if time.Now().After(deadline) {
			t.Fatal("the tab survived a fetch notification")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e := tab.Exit(); e.Reason != host.ExitViolation {
		t.Fatalf("exit %+v", e)
	}
}

// A tab's claim that its popup is sandboxed only restricts it: the popup
// opens sandboxed, with the claimed flags (its own tab process gets them).
// A document the browser recorded as sandboxed cannot open a popup out of
// the sandbox.
func TestSandboxedPopup(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	open := func(path string) (host.OpenTab, bool) {
		t.Helper()
		opened := make(chan host.OpenTab, 1)
		tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), OnOpenTab: func(r host.OpenTab) { opened <- r }})
		if err != nil {
			t.Fatal(err)
		}
		defer tab.Close()
		tab.Navigate(srv.URL + path)
		deadline := time.Now().Add(10 * time.Second)
		for tab.URL() == "" && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		tab.SendInput(platform.MouseEvent{X: 1, Y: 1, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		select {
		case r := <-opened:
			return r, true
		case <-time.After(time.Second):
			return host.OpenTab{}, false
		}
	}
	if r, ok := open("/popup"); !ok || !r.Sandboxed || r.SandboxAllow != "allow-scripts" {
		t.Fatalf("sandboxed popup: %+v %v", r, ok)
	}
	if r, ok := open("/cspsandbox"); ok {
		t.Fatalf("a sandboxed document opened a popup out of its sandbox: %+v", r)
	}
	if r, ok := open("/cspsandbox-s"); !ok || !r.Sandboxed || !r.From.Opaque() {
		t.Fatalf("a sandboxed document's sandboxed popup: %+v %v", r, ok)
	}
}

type clip struct {
	mu     sync.Mutex
	text   string
	writes []string
}

func (c *clip) ReadClipboard() (string, error) { c.mu.Lock(); defer c.mu.Unlock(); return c.text, nil }
func (c *clip) WriteClipboard(s string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writes = append(c.writes, s)
	return nil
}

// The browser decides a tab's clipboard use from its own records, not
// the tab's: no copy or read without the user, one paste shortcut
// allows a few reads, and the profile's clipboard-read decision allows
// reads without one.
func TestClipboardGates(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	for _, allowed := range []bool{false, true} {
		c := &clip{text: "secret"}
		titles := make(chan string, 8)
		tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), Clipboard: c,
			ClipboardRead: func() bool { return allowed },
			OnState:       func(s proto.State) { titles <- s.Title }})
		if err != nil {
			t.Fatal(err)
		}
		next := func() string {
			select {
			case s := <-titles:
				return s
			case <-time.After(10 * time.Second):
				t.Fatal("no report")
			}
			return ""
		}
		tab.Navigate(srv.URL + "/clip")
		want := "first denied"
		if allowed {
			want = "first secret"
		}
		if got := next(); got != want {
			t.Fatalf("allowed=%v: %q, want %q", allowed, got, want)
		}
		tab.SendInput(platform.KeyEvent{Key: "v", Mods: pasteMods(), Down: true})
		want = "reads secret,denied,denied,denied,denied"
		if allowed {
			want = "reads secret,secret,secret,secret,secret"
		}
		if got := next(); got != want {
			t.Fatalf("allowed=%v: %q, want %q", allowed, got, want)
		}
		var writes string
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
			c.mu.Lock()
			writes = strings.Join(c.writes, ",")
			c.mu.Unlock()
			if writes != "" {
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
		c.mu.Lock()
		writes = strings.Join(c.writes, ",")
		c.mu.Unlock()
		if writes != "after input" {
			t.Fatalf("writes %q, want only the one after the key press", writes)
		}
		tab.Close()
	}

	// A paste is for the document it was pressed in: the next one gets
	// no read from it.
	{
		c := &clip{text: "secret"}
		titles := make(chan string, 8)
		tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), Clipboard: c, OnState: func(s proto.State) { titles <- s.Title }})
		if err != nil {
			t.Fatal(err)
		}
		tab.Navigate(srv.URL + "/clipwait")
		for deadline := time.Now().Add(10 * time.Second); tab.URL() == "" && time.Now().Before(deadline); {
			time.Sleep(10 * time.Millisecond)
		}
		tab.SendInput(platform.KeyEvent{Key: "v", Mods: pasteMods(), Down: true})
		tab.Navigate(srv.URL + "/clip")
		select {
		case got := <-titles:
			if got != "first denied" {
				t.Fatalf("a paste in one document read in the next: %q", got)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("no report")
		}
		tab.Close()
	}

	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), Clipboard: &clip{}})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/clipnotify")
	deadline := time.Now().Add(10 * time.Second)
	for tab.Exit().Reason == host.ExitRunning && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if e := tab.Exit(); e.Reason != host.ExitViolation {
		t.Fatalf("clipboard read as a notification: exit %+v", e)
	}
}

// The browser prompts only for the committed top-level origin, after the
// user's input, once per input; notifications are shown only for that
// origin, within the rate limit.
func TestPermissionGates(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	var mu sync.Mutex
	var asked []string
	var notified []string
	locDecision := uint8(proto.DecisionAsk)
	titles := make(chan string, 8)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OnPermission: func(q proto.PermRequest, _ <-chan struct{}) proto.PermResult {
			mu.Lock()
			asked = append(asked, q.Origin)
			mu.Unlock()
			return proto.PermResult{Allow: true}
		},
		OnNotify: func(n host.Notification, ev func(uint8)) {
			mu.Lock()
			notified = append(notified, n.Origin+" "+n.Title)
			mu.Unlock()
		},
		OnNotifyClose: func(uint64) {},
		Location:      fixedLocation{},
		LocationDecision: func(string) (uint8, bool) {
			mu.Lock()
			defer mu.Unlock()
			return locDecision, false
		},
		Coarsen: func(_ string, f location.Fix) (location.Fix, bool) {
			f.Latitude = 1
			return f, true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	next := func() string {
		select {
		case s := <-titles:
			return s
		case <-time.After(10 * time.Second):
			t.Fatal("no report")
		}
		return ""
	}
	tab.Navigate(srv.URL + "/perm")
	if got := next(); got != "first dismissed" {
		t.Fatalf("a prompt without the user: %q", got)
	}
	tab.SendInput(platform.KeyEvent{Key: "a", Down: true})
	if got := next(); got != "asks dismissed,allow,dismissed" {
		t.Fatalf("answers %q", got)
	}
	// The click before a new document allows no prompt there.
	tab.SendInput(platform.MouseEvent{X: 1, Y: 1, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	tab.Navigate(srv.URL + "/perm")
	if got := next(); got != "first dismissed" {
		t.Fatalf("a prompt from the last document's input: %q", got)
	}
	// Location: a first prompt needs no input; the grant is for this
	// document and approximate positions are coarsened by the browser.
	tab.Navigate(srv.URL + "/locask")
	if got := next(); got != "loc code 1,allow,lat 1.00" {
		t.Fatalf("location: %q", got)
	}
	tab.Navigate(srv.URL + "/locnoask")
	if got := next(); got != "loc code 1" {
		t.Fatalf("a location grant kept for the next document: %q", got)
	}
	// A block in Settings ends a stream at once, whatever the tab does.
	mu.Lock()
	locDecision = proto.DecisionAllow
	mu.Unlock()
	tab.Navigate(srv.URL + "/locwatch")
	if got := next(); got != "watch first" {
		t.Fatalf("watch: %q", got)
	}
	mu.Lock()
	locDecision = proto.DecisionBlock
	mu.Unlock()
	tab.RefreshPermissions()
	if got := next(); got != "watch denied" {
		t.Fatalf("after a block: %q", got)
	}
	// An input older than the activation window allows no prompt.
	tab.SendInput(platform.MouseEvent{X: 1, Y: 1, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	time.Sleep(5500 * time.Millisecond)
	tab.Navigate(srv.URL + "/perm")
	if got := next(); got != "first dismissed" {
		t.Fatalf("a prompt after an old input: %q", got)
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(asked) != 2 || asked[0] != srv.URL || asked[1] != srv.URL { // a notification prompt, then location
		t.Fatalf("prompts %q", asked)
	}
	if len(notified) != 4 {
		t.Fatalf("notifications shown %q, want 4 (the burst) of the page's origin", notified)
	}
	for _, o := range notified {
		if o != srv.URL+" n" {
			t.Fatalf("notification %q: not one of the page's own", o)
		}
	}
}

// A compromised tab gets no device labels or system IDs before a grant,
// opens no device without one (nor by system ID), no screen without the
// user's choice, no prompt for another origin, and a grant only for its
// document.
func TestCaptureGates(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	set, err := headless.NewCaptureSet(headless.CaptureOptions{})
	if err != nil {
		t.Fatal(err)
	}
	titles := make(chan string, 8)
	var mu sync.Mutex
	var prompted []string
	var blockedShown bool
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OnCaptureState: func(l host.CaptureLive) {
			mu.Lock()
			blockedShown = blockedShown || l.CameraBlocked || l.MicrophoneBlocked
			mu.Unlock()
		},
		Capture:         set,
		CaptureDecision: func(string) (uint8, uint8) { return proto.DecisionAsk, proto.DecisionAsk },
		OnCapturePrompt: func(p host.CapturePrompt, _ <-chan struct{}) host.CaptureChoice {
			mu.Lock()
			prompted = append(prompted, p.Origin)
			mu.Unlock()
			if len(p.Cameras) == 0 {
				return host.CaptureChoice{}
			}
			return host.CaptureChoice{Allow: true, Camera: p.Cameras[0].ID}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	next := func() string {
		select {
		case s := <-titles:
			return s
		case <-time.After(20 * time.Second):
			t.Fatal("no report")
		}
		return ""
	}
	tab.Navigate(srv.URL + "/capture")
	want := "capture " + strings.Join([]string{proto.CaptureDenied, proto.CaptureDenied, proto.CaptureDenied, proto.CaptureDenied,
		"dismissed", "dismissed", "allow", "ok", proto.CaptureDenied}, ",")
	if got := next(); got != want {
		t.Fatalf("got  %q\nwant %q", got, want)
	}
	tab.Navigate(srv.URL + "/capture2")
	if got := next(); got != "capture2 "+proto.CaptureDenied {
		t.Fatalf("a grant kept for the next document: %q", got)
	}
	mu.Lock()
	if len(prompted) != 1 || prompted[0] != srv.URL || blockedShown {
		t.Fatalf("prompts %q, blocked shown %v", prompted, blockedShown)
	}
	mu.Unlock()

	// A tab that stops reading a device's stream is ended (the browser's
	// writes never wait on it for long).
	tab.Navigate(srv.URL + "/capstall")
	if got := next(); got != "capstall open" {
		t.Fatalf("%q", got)
	}
	deadline := time.Now().Add(20 * time.Second)
	for tab.Exit().Reason == host.ExitRunning {
		if time.Now().After(deadline) {
			t.Fatal("a tab that stopped reading its camera survived")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if set.OpenCount(headless.FakeCameraID) != 0 {
		t.Fatal("the camera stayed open")
	}
}

// A lock needs a document of the tab and a click the browser sent.
func TestPointerLockGates(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	var mu sync.Mutex
	var locks []string
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OnPointerLock: func(on bool, origin string) {
			mu.Lock()
			locks = append(locks, fmt.Sprint(on, " ", origin))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	next := func() string {
		select {
		case s := <-titles:
			return s
		case <-time.After(20 * time.Second):
			t.Fatal("no report")
		}
		return ""
	}
	tab.Navigate(srv.URL + "/plock")
	if got := next(); got != "plock sent" {
		t.Fatalf("%q", got)
	}
	tab.Navigate(srv.URL + "/plock2")
	if got := next(); got != "plock2 ready" {
		t.Fatalf("%q", got)
	}
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	time.Sleep(time.Second)
	if e := tab.Exit(); e.Reason != host.ExitRunning {
		t.Fatalf("exit %+v", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(locks) != 0 {
		t.Fatalf("locks %q", locks)
	}
}

// Fullscreen needs the top-level document's origin and a click in it.
func TestFullscreenGates(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	var mu sync.Mutex
	var calls []string
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OnFullscreen: func(on bool, origin string) {
			mu.Lock()
			calls = append(calls, fmt.Sprint(on, " ", origin))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	next := func() string {
		select {
		case s := <-titles:
			return s
		case <-time.After(20 * time.Second):
			t.Fatal("no report")
		}
		return ""
	}
	tab.Navigate(srv.URL + "/fs")
	if got := next(); got != "fs sent" {
		t.Fatalf("%q", got)
	}
	tab.Navigate(srv.URL + "/fs2")
	if got := next(); got != "fs2 ready" {
		t.Fatalf("%q", got)
	}
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	time.Sleep(time.Second)
	if e := tab.Exit(); e.Reason != host.ExitRunning {
		t.Fatalf("exit %+v", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 0 {
		t.Fatalf("fullscreen %q", calls)
	}
}

// After the browser ends a lock (Escape), a tab that takes it again at
// once needs a new click: input from before Escape does not count.
func TestRelockAfterEscape(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	var mu sync.Mutex
	var calls []string
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OnPointerLock: func(on bool, origin string) {
			mu.Lock()
			calls = append(calls, fmt.Sprint(on))
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/relock")
	select {
	case got := <-titles:
		if got != "relock ready" {
			t.Fatalf("%q", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// A key press while locked, then Escape (the browser's).
	tab.SendInput(platform.KeyEvent{Key: "w", Code: "KeyW", Down: true})
	tab.SendInput(platform.KeyEvent{Key: "w", Code: "KeyW"})
	time.Sleep(100 * time.Millisecond)
	tab.SetPointerLockState(false)
	time.Sleep(time.Second)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 1 {
		t.Fatalf("locks %q", calls)
	}
}

func startInputLocks(t *testing.T, path string) (*host.Tab, func() []string) {
	t.Helper()
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	var mu sync.Mutex
	var calls []string
	var tab *host.Tab
	rec := func(on bool, origin string) {
		mu.Lock()
		calls = append(calls, fmt.Sprint(on))
		mu.Unlock()
	}
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState:       func(s proto.State) { titles <- s.Title },
		OnPointerLock: rec, OnFullscreen: rec,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tab.Close)
	tab.Navigate(srv.URL + path)
	select {
	case got := <-titles:
		if got != "in ready" {
			t.Fatalf("%q", got)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	return tab, func() []string {
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
}

func key(tab *host.Tab, k string) {
	tab.SendInput(platform.KeyEvent{Key: k, Down: true})
	tab.SendInput(platform.KeyEvent{Key: k})
}

// Escape and bare modifiers are no gesture: after Escape ended a lock,
// a second Escape or a modifier does not let the tab lock again; a
// letter does.
func TestLockKeysAreNoGesture(t *testing.T) {
	tab, calls := startInputLocks(t, "/inlock")
	key(tab, "a")
	if got := calls(); len(got) != 1 {
		t.Fatalf("calls %q", got)
	}
	tab.SetPointerLockState(false) // Escape
	for _, k := range []string{"Escape", "Shift", "Control", "Alt", "Meta"} {
		key(tab, k)
	}
	if got := calls(); len(got) != 1 {
		t.Fatalf("a modifier or Escape relocked: %q", got)
	}
	key(tab, "b")
	if got := calls(); len(got) != 2 {
		t.Fatalf("calls %q", got)
	}
}

// After the user left fullscreen, a click does not let the tab enter it
// again at once (the engine's re-entry delay, enforced by the browser).
func TestFullscreenReentryDelay(t *testing.T) {
	tab, calls := startInputLocks(t, "/infs")
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	if got := calls(); len(got) != 1 {
		t.Fatalf("calls %q", got)
	}
	tab.SetFullscreenState(false) // Escape
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	if got := calls(); len(got) != 1 {
		t.Fatalf("re-entered at once: %q", got)
	}
	time.Sleep(1100 * time.Millisecond)
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	if got := calls(); len(got) != 2 {
		t.Fatalf("calls %q", got)
	}
}

// pasteMods: the paste shortcut's modifier (Cmd on macOS).
func pasteMods() platform.Mods {
	if runtime.GOOS == "darwin" {
		return platform.ModMeta
	}
	return platform.ModCtrl
}

// The browser shows a tab's context menu only after the user asked for
// one (here a right click), once per request, with the page and frame
// addresses from its own records; a touch selection only after a long
// press.
func TestContextMenuGates(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	var mu sync.Mutex
	var menus []proto.ContextMenu
	sels := 0
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OnContextMenu: func(m proto.ContextMenu, _ host.Opener) {
			mu.Lock()
			menus = append(menus, m)
			mu.Unlock()
		},
		OnTouchSelection: func(proto.TouchSelection) {
			mu.Lock()
			sels++
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/menu")
	select {
	case s := <-titles:
		if s != "menu ready" {
			t.Fatalf("%q", s)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	if len(menus) != 0 || sels != 0 {
		t.Fatalf("unasked: menus %+v, selections %d", menus, sels)
	}
	mu.Unlock()
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseUp, Button: platform.ButtonRight})
	time.Sleep(time.Second)
	if e := tab.Exit(); e.Reason != host.ExitRunning {
		t.Fatalf("exit %+v", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(menus) != 1 || sels != 0 {
		t.Fatalf("after one right click: menus %+v, selections %d", menus, sels)
	}
	m := menus[0]
	if want := srv.URL + "/menu"; m.PageURL != want || m.FrameURL != want {
		t.Errorf("addresses not the browser's: page %q frame %q, want %q", m.PageURL, m.FrameURL, want)
	}
	if m.LinkURL != "https://evil.example/" {
		t.Errorf("link %q", m.LinkURL) // what is under the pointer is the page's to say
	}
}

// A tab gets at most proto.MaxAudioOut output streams, named as the
// browser names them, and is ended when it sends more samples than its
// credit.
func TestAudioOutputGates(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	var mu sync.Mutex
	var names []string
	var streams []platform.AudioStream
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OpenAudio: func(c platform.AudioConfig) (platform.AudioStream, error) {
			// paused: nothing is taken, so the credit runs out
			s, err := headless.NewAudioStream(c)
			if err != nil {
				return nil, err
			}
			s.Pause()
			mu.Lock()
			names, streams = append(names, c.Name), append(streams, s)
			mu.Unlock()
			return s, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/audio")
	select {
	case s := <-titles:
		if s != fmt.Sprintf("audio %d", proto.MaxAudioOut) {
			t.Fatalf("%q", s)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	select {
	case <-tab.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("a tab beyond its audio credit kept running")
	}
	mu.Lock()
	defer mu.Unlock()
	for _, n := range names {
		if n != "Ombrine" {
			t.Errorf("stream named %q in the system's mixer", n)
		}
	}
	for i, s := range streams {
		select {
		case <-s.Done():
		case <-time.After(5 * time.Second):
			t.Errorf("stream %d still open after the tab ended", i)
		}
	}
}

// loudRec is a real-time silent stream that records whether it got
// sound.
type loudRec struct {
	*headless.AudioStream
	loud atomic.Bool
}

func (r *loudRec) Write(p []float32) (int, error) {
	for _, v := range p {
		if v > 0.1 {
			r.loud.Store(true)
			break
		}
	}
	return r.AudioStream.Write(p)
}

// A tab that plays sound with no input is silent until the user clicks
// in it (the browser's autoplay gate, not the tab's), and is not
// reported audible meanwhile; a same-origin navigation keeps the user's
// click, another origin needs a new one; the Autoplay setting "allow"
// lets sound play at once.
func TestAudioAutoplayGate(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	other := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	for _, mode := range []uint8{proto.AutoplayStandard, proto.AutoplayAllow} {
		t.Run(fmt.Sprint(mode), func(t *testing.T) {
			titles := make(chan string, 8)
			var rec atomic.Pointer[loudRec]
			var audible atomic.Bool
			tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
				OnState:      func(s proto.State) { titles <- s.Title },
				AutoplayMode: func(string) uint8 { return mode },
				OnAudible:    func(on bool) { audible.Store(on) },
				OpenAudio: func(c platform.AudioConfig) (platform.AudioStream, error) {
					s, err := headless.NewAudioStream(c)
					if err != nil {
						return nil, err
					}
					r := &loudRec{AudioStream: s}
					rec.Store(r)
					return r, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer tab.Close()
			wait := func(want string) {
				t.Helper()
				select {
				case s := <-titles:
					if s != want {
						t.Fatalf("%q, want %q", s, want)
					}
				case <-time.After(20 * time.Second):
					t.Fatalf("no %q", want)
				}
			}
			loud := func(d time.Duration) bool {
				for end := time.Now().Add(d); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
					if r := rec.Load(); r != nil && r.loud.Load() {
						return true
					}
				}
				return false
			}
			reset := func() {
				if r := rec.Load(); r != nil {
					r.loud.Store(false)
				}
			}
			tab.Navigate(srv.URL + "/loud")
			wait("loud")
			if mode == proto.AutoplayAllow {
				if !loud(5 * time.Second) {
					t.Fatal("no sound with autoplay allowed")
				}
				return
			}
			if loud(700*time.Millisecond) || audible.Load() {
				t.Fatalf("sound without input (audible %v)", audible.Load())
			}
			tab.SendInput(platform.MouseEvent{X: 10, Y: 10, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
			tab.SendInput(platform.MouseEvent{X: 10, Y: 10, Kind: platform.MouseUp, Button: platform.ButtonLeft})
			if !loud(5*time.Second) || !audible.Load() {
				t.Fatalf("no sound after a click (audible %v)", audible.Load())
			}
			tab.Navigate(srv.URL + "/loud") // same origin: the click still counts
			wait("loud again")
			reset()
			if !loud(3 * time.Second) {
				t.Fatal("a same-origin navigation silenced the tab")
			}
			tab.Navigate(other + "/loud") // another origin: silent again
			wait("loud again")
			time.Sleep(100 * time.Millisecond) // samples queued before the commit
			reset()
			if loud(700 * time.Millisecond) {
				t.Fatal("sound after a navigation to another origin, without input")
			}
		})
	}
}

// The menu of a sandboxed document (CSP sandbox) carries an opaque
// opener: the UI must not give its links the document's site.
func TestContextMenuOpaqueOpener(t *testing.T) {
	skipUnavailable(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Content-Security-Policy", "sandbox")
		w.Write([]byte("<title>x</title>"))
	}))
	defer srv.Close()
	titles := make(chan string, 8)
	openers := make(chan host.Opener, 4)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState:       func(s proto.State) { titles <- s.Title },
		OnContextMenu: func(_ proto.ContextMenu, o host.Opener) { openers <- o },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/menu")
	select {
	case <-titles:
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseUp, Button: platform.ButtonRight})
	select {
	case o := <-openers:
		if !o.Opaque() || o.URL() != srv.URL+"/menu" {
			t.Errorf("opener %q opaque %v", o.URL(), o.Opaque())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no menu")
	}
}

// A tab cannot pile up audio controls in the browser: one drain at a
// time per stream (the others are refused while it waits, also once
// canceled), and a control sent as a notification ends the tab.
func TestAudioDrainFlood(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OpenAudio: func(c platform.AudioConfig) (platform.AudioStream, error) {
			s, err := headless.NewAudioStream(c)
			if err == nil {
				s.Pause() // the drain waits
			}
			return s, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	before := runtime.NumGoroutine()
	tab.Navigate(srv.URL + "/audiodrain")
	select {
	case s := <-titles:
		if s != "audiodrain busy 200" {
			t.Fatalf("%q", s)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no report")
	}
	if n := runtime.NumGoroutine(); n > before+40 {
		t.Errorf("%d goroutines after the flood (%d before)", n, before)
	}
	select {
	case <-tab.Done():
	case <-time.After(20 * time.Second):
		t.Fatal("a tab sending an audio control as a notification kept running")
	}
}

// A tab that makes its own top-level record opaque (KOpaqueClient) and
// asks fullscreen as "null" gets it named with its site: the notice
// follows the URL the browser committed, which the tab cannot change.
func TestFullscreenRelabelledTop(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	got := make(chan string, 4)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title },
		OnFullscreen: func(on bool, origin string) {
			if on {
				got <- origin
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/relabel")
	select {
	case s := <-titles:
		if s != "relabel ready" {
			t.Fatalf("%q", s)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	tab.SendInput(platform.MouseEvent{X: 5, Y: 5, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	select {
	case o := <-got:
		if o != srv.URL {
			t.Errorf("fullscreen named %q, want %q", o, srv.URL)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no fullscreen")
	}
}

// A tab on a web page cannot have the browser search for it, even
// after it showed about:search (whose request is only for the page the
// browser committed).
func TestSearchNotGranted(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), SearchEndpoint: srv.URL + "/html/",
		OnState: func(s proto.State) { titles <- s.Title }})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	// The browser's search first: its grant must not outlive the page.
	if err := tab.Navigate("about:search?q=x"); err != nil {
		t.Fatal(err)
	}
	tab.Navigate(srv.URL + "/search")
	select {
	case s := <-titles:
		if s != "search denied" {
			t.Errorf("%q", s)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	if e := tab.Exit(); e.Reason != host.ExitRunning {
		t.Fatalf("exit %+v", e)
	}
}

// The user's Back lets a search page of the tab's history fetch again,
// but not after a newer navigation: the stale step commits nothing.
func TestSearchStaleHistoryStep(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), SearchEndpoint: srv.URL + "/html/",
		OnState: func(s proto.State) { titles <- s.Title }})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	if err := tab.Navigate("about:search?q=x"); err != nil {
		t.Fatal(err)
	}
	if err := tab.Command(proto.Command{Op: proto.CmdBack}); err != nil {
		t.Fatal(err)
	}
	tab.Navigate(srv.URL + "/after") // newer than the Back
	select {
	case s := <-titles:
		if s != "after denied" {
			t.Errorf("%q", s)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no report")
	}
	if tab.OnSearchPage() {
		t.Error("the stale step committed a search page")
	}
}

func TestHostileIgnoresStopIsKilled(t *testing.T) {
	skipUnavailable(t)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader()})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.StopScript()
	select {
	case <-tab.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("hostile tab survived ignored stop")
	}
	tab.Close()
	if tab.Exit().Reason != host.ExitKilled {
		t.Fatal(tab.Exit())
	}
}

func TestHostileCannotPromptOrVetoClose(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	var prompts atomic.Int32
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), OnDialog: func(proto.Dialog, <-chan struct{}) proto.DialogResult { prompts.Add(1); return proto.DialogResult{} }})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/unload")
	end := time.Now().Add(5 * time.Second)
	for tab.URL() == "" && time.Now().Before(end) {
		time.Sleep(10 * time.Millisecond)
	}
	tab.SendInput(platform.KeyEvent{Key: "a", Down: true})
	time.Sleep(200 * time.Millisecond)
	if prompts.Load() != 0 {
		t.Fatal("unsolicited beforeunload prompt")
	}
	result := make(chan bool, 1)
	tab.ConfirmClose(func(ok bool) { result <- ok })
	select {
	case ok := <-result:
		if !ok {
			t.Fatal("forged veto accepted")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("close blocked")
	}
}

func TestHostileNonStreamReplies(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(), OnDownload: func(Download host.Download) { t.Error("invalid download delivered") }})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/empty-download")
	end := time.Now().Add(5 * time.Second)
	for tab.URL() == "" && time.Now().Before(end) {
		time.Sleep(10 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, release, err := tab.DiscardSnapshot(ctx)
	release()
	if err == nil {
		t.Fatal("ordinary discard reply accepted")
	}
	tab.SendInput(platform.KeyEvent{Key: "a", Down: true})
	time.Sleep(200 * time.Millisecond)
	if tab.Err() != nil {
		t.Fatal(tab.Err())
	}
}

// A tab that maps shared memory of its own is charged for it: the
// process budget counts resident shared memory in full, not under the
// frame reservation (d30212378), so a tab cannot slip 64 MiB past a
// budget that only anonymous memory would cross.
func TestOwnShmemCharged(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the accounting of a tab's own shared memory is a Linux case")
	}
	skipUnavailable(t)
	srv := server(t)
	titles := make(chan string, 8)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader(),
		OnState: func(s proto.State) { titles <- s.Title }})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	before, ok := tab.ProcessMemory()
	if !ok || before <= 0 {
		t.Fatalf("idle tab: %d %v", before, ok)
	}
	tab.Navigate(srv.URL + "/shmem")
	select {
	case s := <-titles:
		if s != "mapped" {
			t.Fatalf("report %q", s)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the tab never mapped its shared memory")
	}
	const sz = 64 << 20
	deadline := time.Now().Add(10 * time.Second)
	for {
		n, ok := tab.ProcessMemory()
		if ok && n >= before+sz-(4<<20) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("memory %d -> %d: the mapped %d MiB are not charged", before, n, sz>>20)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A save response that names a resource outside the companion folder
// ("../escape.txt") is refused whole: none of what a tab names is
// written, the save fails rather than dropping the one file.
func TestSaveTraversalNameRefused(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	tab, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader()})
	if err != nil {
		t.Fatal(err)
	}
	defer tab.Close()
	tab.Navigate(srv.URL + "/quiet")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	saved, err := tab.SavePage(ctx, engine.SaveOptions{Format: engine.SaveComplete})
	if err == nil {
		t.Fatalf("a save with a traversal resource name was accepted: %+v", saved)
	}
}

func TestHostileMemoryClaimStopsOnlyItself(t *testing.T) {
	skipUnavailable(t)
	srv := server(t)
	quiet, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader()})
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.Close()
	liar, err := host.Start(host.Options{W: 64, H: 64, Loader: netload.NewLoader()})
	if err != nil {
		t.Fatal(err)
	}
	defer liar.Close()
	quiet.Navigate(srv.URL + "/quiet")
	liar.Navigate(srv.URL + "/memory-forge")
	select {
	case <-liar.Done():
	case <-time.After(10 * time.Second):
		t.Fatal("lying tab did not stop itself")
	}
	if quiet.Err() != nil {
		t.Fatal("memory report affected other tab", quiet.Err())
	}
	liar.Close()
	if liar.Exit().Reason != host.ExitKilled {
		t.Fatal(liar.Exit())
	}
}
