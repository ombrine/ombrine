package proto

import (
	"image"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"browser/netload"
	"browser/platform"
	"browser/tabproc/broker"
	"browser/tabproc/frames"
)

const shm = 64 << 20

// TestInitProtocolVersion: the first field of an Init message is the
// wire protocol version, and a mismatch is refused with an error that
// names it (the browser and the tab binary do not match), not with a
// malformed message somewhere later in the session.
func TestInitProtocolVersion(t *testing.T) {
	l, err := frames.Plan(shm, 64, 64)
	if err != nil {
		t.Fatal(err)
	}
	b := Init{W: 64, H: 64, DPR: 1, Layout: l}.Encode()
	if _, err := DecodeInit(b, shm); err != nil {
		t.Fatalf("current version refused: %v", err)
	}
	b[0]++ // a version this tab does not speak
	if _, err := DecodeInit(b, shm); err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Fatalf("version mismatch: %v, want an error naming the protocol version", err)
	}
	if _, err := DecodeInit(nil, shm); err == nil {
		t.Fatal("empty Init accepted")
	}
}

func TestRoundTrips(t *testing.T) {
	l, err := frames.Plan(shm, 640, 480)
	if err != nil {
		t.Fatal(err)
	}
	in := Init{W: 640, H: 480, DPR: 2, Scripting: true, Layout: l, MaxTouchPoints: 10, MobileViewport: true, PhoneUI: true, Bench: true, Sandbox: true, SandboxAllow: "allow-scripts allow-popups",
		Display: Display{PrefersDark: true, Contrast: "more"}}
	if got, err := DecodeInit(in.Encode(), shm); err != nil || !reflect.DeepEqual(got, in) {
		t.Fatalf("init: %+v %v", got, err)
	}
	if _, err := DecodeInit(in.Encode(), 1<<20); err == nil {
		t.Fatal("layout beyond the shared memory accepted")
	}
	rs := Resize{W: 640, H: 480, Layout: l}
	if got, err := DecodeResize(rs.Encode(), shm); err != nil || got != rs {
		t.Fatalf("resize: %+v %v", got, err)
	}
	nv := Navigate{URL: "https://example.com/a", Token: 7}
	if got, err := DecodeNavigate(nv.Encode()); err != nil || got != nv {
		t.Fatalf("navigate: %+v %v", got, err)
	}
	st := State{Title: "T", URL: "https://example.com/", Loading: true, Scale: 1.5, MinScale: 0.25, MaxScale: 5}
	if got, seq, err := DecodeState(EncodeState(st, 9)); err != nil || got != st || seq != 9 {
		t.Fatalf("state: %+v %d %v", got, seq, err)
	}
	for _, bad := range []State{{Scale: math.NaN()}, {MaxScale: MaxPageScale + 1}, {MinScale: -1}, {MinScale: 2, MaxScale: 1}} {
		if _, _, err := DecodeState(EncodeState(bad, 1)); err == nil {
			t.Errorf("state %+v decoded", bad)
		}
	}
	a := frames.Announce{Slot: 1, Gen: 3, Damage: image.Rect(1, 2, 30, 40)}
	if e, got, err := DecodeFrame(EncodeFrame(2, a)); err != nil || e != 2 || got != a {
		t.Fatalf("frame: %d %+v %v", e, got, err)
	}
	for _, ev := range []platform.Event{
		platform.MouseEvent{X: 10, Y: 20, Button: 2, Buttons: 2, Mods: 1, Kind: platform.MouseDown},
		platform.MouseEvent{X: 1, Y: 2, Kind: platform.MouseMove, DX: -3.5, DY: 7}, // a locked move
		platform.WheelEvent{X: 1, Y: 2, DX: 0.5, DY: -3, DeltaMode: platform.DeltaLine, Precise: true, Phase: platform.WheelPhaseChanged},
		platform.KeyEvent{Key: "é", Code: "KeyE", Text: "é", Down: true},
	} {
		if got, err := DecodeInput(EncodeInput(ev)); err != nil || !reflect.DeepEqual(got, ev) {
			t.Fatalf("input %T: %+v %v", ev, got, err)
		}
	}
	if EncodeInput(platform.ResizeEvent{W: 1, H: 1}) != nil {
		t.Fatal("resize event encoded as input")
	}
	q := broker.NetRequest{Client: 4, Replaces: 9, TaintedOrigin: true, URL: "https://example.com/x", Method: "POST", Header: http.Header{"X-A": {"1", "2"}},
		Body: []byte("b"), Dest: netload.DestStyle, Mode: "no-cors", Credentials: "include", FrameParent: 0}
	if got, err := DecodeRequest(EncodeRequest(q)); err != nil || !reflect.DeepEqual(got, q) {
		t.Fatalf("request: %+v %v", got, err)
	}
	u, _ := url.Parse("https://example.com/final")
	resp := &netload.Response{Client: 5, URL: u, URLList: []*url.URL{u}, Status: 200, StatusText: "OK",
		Header: http.Header{"Content-Type": {"text/html"}}, ContentType: "text/html", Body: []byte("<p>")}
	got, complete, err := DecodeHead(EncodeHead(resp, false))
	if err != nil || complete || got.Status != 200 || got.URL.String() != u.String() || string(got.Body) != "<p>" || got.Client != 5 {
		t.Fatalf("head: %+v %v %v", got, complete, err)
	}
	if got, complete, err := DecodeHead(EncodeHead(resp, true)); err != nil || !complete || len(got.Body) != 0 {
		t.Fatalf("complete head: %+v %v", got, err)
	}
}

func TestStateClipsUTF8(t *testing.T) {
	long := ""
	for len(long) < maxTitle+10 {
		long += "é"
	}
	got, _, err := DecodeState(EncodeState(State{Title: long}, 1))
	if err != nil || len(got.Title) > maxTitle || !utf8Valid(got.Title) {
		t.Fatalf("title %d bytes, %v", len(got.Title), err)
	}
}

func utf8Valid(s string) bool {
	for _, r := range s {
		if r == 0xFFFD {
			return false
		}
	}
	return true
}

// Decoders never panic and never accept trailing or truncated input.
func FuzzDecoders(f *testing.F) {
	l, _ := frames.Plan(shm, 64, 64)
	f.Add(Init{W: 64, H: 64, DPR: 1, Layout: l}.Encode())
	f.Add(EncodeInput(platform.KeyEvent{Key: "a"}))
	f.Add(EncodeFrameGone(7))
	f.Add([]byte("amazon.fr"))
	f.Add(EncodeClipChunk("copied", true))
	f.Add(LocationFix{Latitude: 48.85, Longitude: 2.35, Accuracy: 10, Timestamp: 1}.Encode())
	f.Add(LocationStart{High: true}.Encode())
	f.Add(EncodeDevices([]platform.DeviceInfo{{ID: "h", Kind: platform.VideoInput, Label: "cam", Formats: []platform.VideoFormat{{Width: 640, Height: 480, FPS: 30, Pix: platform.PixI420}}}}))
	f.Add(FrameHead{Width: 2, Height: 2, Pix: int(platform.PixI420), Strides: [3]int{2, 1, 1}, Lens: [3]int{4, 1, 1}, Planes: 3}.Encode())
	f.Add(AudioHead{SampleRate: 48000, Channels: 1, Frames: 480}.Encode())
	f.Add(CaptureRequest{Origin: "https://a.example", Camera: true, Cameras: []string{"h"}}.Encode())
	f.Add(CaptureDecision{Allow: true, Camera: "h"}.Encode())
	f.Add(PermRequest{Kind: PermNotifications, Origin: "https://a"}.Encode())
	f.Add(PermState{Origin: "https://a", Notifications: DecisionAllow}.Encode())
	f.Add(Notification{ID: 1, Origin: "https://a", Title: "t", Body: "b"}.Encode())
	f.Add(NotifyEvent{ID: 1, Event: NotifyClicked}.Encode())
	f.Add(EncodeRequest(broker.NetRequest{URL: "https://a/", Mode: "cors", Credentials: "omit"}))
	u, _ := url.Parse("https://a/")
	f.Add(EncodeHead(&netload.Response{URL: u, Status: 200}, false))
	f.Add(EncodeCommand(Command{Op: CmdFind, Flags: FindNext, Str: "x"}))
	f.Add(EncodeFind(FindResult{Query: "x", Active: 1, Total: 2}))
	f.Add(EncodeState(State{Title: "t", CanBack: true, Cursor: 2}, 1))
	f.Add(EncodeDialog(Dialog{Kind: "prompt", Message: "m", Default: "d", Origin: "https://a"}))
	f.Add(EncodeDialogResult(DialogResult{OK: true, Value: "v"}))
	f.Add(EncodeOpenTab(OpenTab{URL: "https://a/", Initiator: "https://b/"}))
	f.Add(EncodeDownload(Download{URL: "https://a/f", Method: "POST", Body: []byte("x=1")}))
	f.Add(PointerLock{On: true, Origin: "https://a"}.Encode())
	f.Add(DocCookie{Doc: 1, URL: "https://a/p", Line: "k=v"}.Encode())
	f.Add(EncodeCookieReply("a=1; b=2"))
	f.Fuzz(func(t *testing.T, b []byte) {
		DecodeDocCookie(b)
		DecodeCookieReply(b)
		DecodePointerLock(b)
		DecodeFrameGone(b)
		DecodeProcName(b)
		DecodeClipChunk(b)
		DecodePermRequest(b)
		DecodePermResult(b)
		DecodePermState(b)
		DecodeNotification(b)
		DecodeNotifyEvent(b)
		DecodeLocationStart(b)
		DecodeLocationFix(b)
		DecodeDevices(b)
		DecodeCameraOpen(b)
		DecodeDisplayOpen(b)
		DecodeFormat(b)
		DecodeFrameHead(b)
		DecodeAudioOpen(b)
		DecodeAudioHead(b)
		DecodeCaptureRequest(b)
		DecodeCaptureDecision(b)
		DecodeID(b)
		DecodeDialog(b)
		DecodeDialogResult(b)
		DecodeOpenTab(b)
		DecodeDownload(b)
		DecodeCommand(b)
		DecodeFind(b)
		DecodeInit(b, shm)
		DecodeResize(b, shm)
		DecodeNavigate(b)
		DecodeFrameAck(b)
		DecodeState(b)
		DecodeFrame(b)
		DecodeInput(b)
		DecodeRequest(b)
		DecodeHead(b)
	})
}

func TestCommandAndFind(t *testing.T) {
	for _, c := range []Command{{Op: CmdBack}, {Op: CmdGoTo, N: -3}, {Op: CmdFind, Flags: FindBackward | FindCase, Str: "été"}, {Op: CmdZoom, F: 1.5}} {
		got, err := DecodeCommand(EncodeCommand(c))
		if err != nil || got != c {
			t.Errorf("%+v: %+v %v", c, got, err)
		}
	}
	for _, c := range []Command{{}, {Op: cmdEnd}, {Op: CmdZoom, F: 100}, {Op: CmdGoTo, N: 1 << 40}, {Op: CmdFind, Flags: 0xff}} {
		if _, err := DecodeCommand(EncodeCommand(c)); err == nil {
			t.Errorf("%+v accepted", c)
		}
	}
	f := FindResult{Query: "q", Active: 2, Total: 5, Final: true}
	if got, err := DecodeFind(EncodeFind(f)); err != nil || got != f {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := DecodeFind(EncodeFind(FindResult{Active: 3, Total: 1})); err == nil {
		t.Error("active match beyond the total accepted")
	}
	st := State{Title: "t", URL: "https://a/", CanBack: true, Status: "https://a/x", Cursor: 2}
	if got, seq, err := DecodeState(EncodeState(st, 7)); err != nil || got != st || seq != 7 {
		t.Errorf("%+v %d %v", got, seq, err)
	}
	if _, _, err := DecodeState(EncodeState(State{Cursor: 200}, 1)); err == nil {
		t.Error("cursor out of range accepted")
	}
}

func TestPointerLockMessage(t *testing.T) {
	p := PointerLock{On: true, Origin: "https://a.example"}
	if got, err := DecodePointerLock(p.Encode()); err != nil || got != p {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := DecodePointerLock(append(p.Encode(), 0)); err == nil {
		t.Error("trailing bytes accepted")
	}
	for _, d := range []float64{math.NaN(), math.Inf(1), 2e6} {
		if _, err := DecodeInput(EncodeInput(platform.MouseEvent{Kind: platform.MouseMove, DX: d})); err == nil {
			t.Errorf("DX %v accepted", d)
		}
	}
}

func TestPageUIMessages(t *testing.T) {
	d := Dialog{Kind: "confirm", Message: "m", Default: "", Origin: "https://a", Reload: true, OfferSuppress: true}
	if got, err := DecodeDialog(EncodeDialog(d)); err != nil || got != d {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := DecodeDialog(EncodeDialog(Dialog{Kind: "file"})); err == nil {
		t.Error("unknown dialog kind accepted")
	}
	r := DialogResult{OK: true, Suppress: true, Value: "v"}
	if got, err := DecodeDialogResult(EncodeDialogResult(r)); err != nil || got != r {
		t.Errorf("%+v %v", got, err)
	}
	o := OpenTab{URL: "https://a/", Initiator: "https://b/", ReferrerPolicy: "origin", Sandboxed: true, SandboxAllow: "allow-scripts"}
	if got, err := DecodeOpenTab(EncodeOpenTab(o)); err != nil || got != o {
		t.Errorf("%+v %v", got, err)
	}
	dl := Download{URL: "https://a/f", Method: "POST", Body: []byte("a=1"), ContentType: "application/x-www-form-urlencoded", Suggested: "f.txt", Frame: true}
	got, err := DecodeDownload(EncodeDownload(dl))
	if err != nil || got.URL != dl.URL || string(got.Body) != "a=1" || got.Suggested != "f.txt" || !got.Frame {
		t.Errorf("%+v %v", got, err)
	}
	for _, bad := range []Download{{URL: ""}, {URL: "https://a/", Method: "PUT"}, {URL: "https://a/", Body: []byte("x")}} {
		if _, err := DecodeDownload(EncodeDownload(bad)); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
}

func TestFrameGone(t *testing.T) {
	for _, id := range []uint64{0, 7, ^uint64(0)} {
		b := EncodeFrameGone(id)
		if got, err := DecodeFrameGone(b); err != nil || got != id {
			t.Fatalf("%d: %d %v", id, got, err)
		}
		for i := 0; i < len(b); i++ {
			if _, err := DecodeFrameGone(b[:i]); err == nil {
				t.Fatal("truncated ID accepted")
			}
		}
		if _, err := DecodeFrameGone(append(b, 0)); err == nil {
			t.Fatal("trailing byte accepted")
		}
	}
}

func TestPermStateAutoplay(t *testing.T) {
	s := PermState{Origin: "https://a", Camera: DecisionBlock, Autoplay: AutoplayBlockAudio, Seq: 7}
	got, err := DecodePermState(s.Encode())
	if err != nil || got != s {
		t.Fatalf("%+v, %v", got, err)
	}
	s.Autoplay = AutoplayBlockAll + 1
	if _, err := DecodePermState(s.Encode()); err == nil {
		t.Fatal("an unknown autoplay setting decoded")
	}
}
