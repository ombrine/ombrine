// Package proto defines the messages between the browser and a tab
// process (docs/tab-isolation.md) on top of tabproc/wire. Every decoder
// treats its input as hostile: sizes and counts are bounded, and a
// message that does not decode exactly is an error.
package proto

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"browser/netload"
	"browser/platform"
	"browser/tabproc/broker"
	"browser/tabproc/frames"
	"browser/tabproc/wire"
)

// Message kinds. Calls expect a reply; notifications (Notify) do not.
const (
	// Parent to tab.
	KInit     wire.Kind = 1 + iota // call: Init; empty reply once the page exists
	KNavigate                      // notify: Navigate
	KInput                         // notify: one input event
	KResize                        // call: Resize; empty reply once the new layout is in use
	KFrameAck                      // notify: slot and generation the parent has copied
	// Tab to parent.
	KFrame // notify: frames.Announce
	KState // notify: State
	KFetch // stream call: broker.NetRequest; stream: response head, then body
	// Parent to tab (added after the first kinds: values must not move).
	KVisible   // notify: one byte, 1 if the tab is shown
	KTrim      // notify: one byte, 1 to also drop decoded images: release what can be rebuilt
	KCommand   // notify: Command (parent to tab)
	KFind      // notify: FindResult (tab to parent)
	KDialog    // call: Dialog (tab to parent); reply: DialogResult, once the user answered
	KOpenTab   // notify: OpenTab (tab to parent)
	KDownload  // notify: Download (tab to parent)
	KFrameGone // notify: broker document ID (tab to parent)
	KProcName  // notify: the name the tab process shows (parent to tab; ProcName)
	KClipRead  // stream call: empty (tab to parent); stream: the clipboard's text
	KClipWrite // call: ClipChunk (tab to parent): part of a text to copy; empty reply once taken

	KPermRequest           // call: PermRequest (tab to parent); reply: PermResult once the user answered
	KPermState             // notify: PermState (parent to tab): the committed site's stored decisions
	KNotify                // notify: Notification (tab to parent): show it
	KNotifyClose           // notify: notification ID (tab to parent)
	KNotifyEvent           // notify: NotifyEvent (parent to tab)
	KCaptureDevices        // call (tab to parent): empty; reply: EncodeDevices
	KCaptureDevicesChanged // notify (parent to tab): empty
	KCapturePrompt         // call: CaptureRequest (tab to parent); reply: CaptureDecision
	KCameraOpen            // stream call: CameraOpen; stream: EncodeFormat, then FrameHead and planes per frame
	KDisplayOpen           // stream call: DisplayOpen; stream: as KCameraOpen
	KAudioOpen             // stream call: AudioOpen; stream: AudioHead, then chunks
	KCaptureWatch          // notify (tab to parent): empty; the page listens for device changes
	KPointerLock           // notify (tab to parent): PointerLock; the page locks or unlocks the pointer
	KPointerUnlock         // notify (parent to tab): empty; the browser ended or refused the lock
	KFullscreen            // notify (tab to parent): PointerLock (On, Origin); the page enters or leaves fullscreen
	KFullscreenState       // notify (parent to tab): one byte, 1 = fullscreen; the window's state for the page
	KCaptureBlocked        // notify (tab to parent): two bytes (camera, microphone), 1 = the page's request was refused by a stored block
	KCaptureSelf           // notify (tab to parent): one byte, 1 = the page captures this tab ("this tab" in the prompt)
	KStopSelfCapture       // notify (parent to tab): empty; Stop in the indicators: end the page's capture of this tab
	KLocation              // stream call: LocationStart (tab to parent); stream: LocationFix records, ending with LocationDenied or LocationUnavailable
	KTouchAck              // notify (tab to parent): TouchAck, the page's answer to a touch event sent by EncodeTouch
	KContextMenu           // notify (tab to parent): ContextMenu; the page's context menu opens (menu.go)
	KTouchSelection        // notify (tab to parent): TouchSelection; the touch selection's extent changed
	KLongPressAck          // notify (tab to parent): LongPressAck, what a long press sent as input (EncodeLongPress) did
	KContextImage          // stream call (parent to tab): a context menu ID; stream: ImageHead (8 bytes), then the RGBA rows
	KWidgetStorage         // stream call (tab to parent): app storage operations (widget.go)
	KAudioOutOpen          // call (tab to parent): AudioOutOpen; reply: AudioOutReady (audio.go)
	KAudioOutData          // notify (tab to parent): AudioOutData, samples for a stream
	KAudioOutCtl           // call (tab to parent): AudioOutCtl; reply: AudioOutState once done
	KAudioOutState         // notify (parent to tab): AudioOutState, a stream's progress
	KOpaqueClient          // call (tab to parent): OpaqueClient; reply: the opaque document's ID (u64)
	KSearch                // stream call (tab to parent): SearchReq; stream: SearchHead, then the body (search.go)
	KSearchLocal           // notification (parent to tab): u64, the local record of a search page a history step returned to (search.go)
	KMediaSession          // notification (tab to parent): MediaSession, for the OS media controls (mediasession.go)
	KMediaAction           // notification (parent to tab): MediaAction, from the OS media controls (mediasession.go)
	KMediaArtwork          // notification (tab to parent): the session's artwork, a PNG (empty: none; mediasession.go)
	KCookieGet             // call (tab to parent): DocCookie; reply: the document's script-visible cookies (cookie.go)
	KCookieSet             // call (tab to parent): DocCookie with Line; empty reply once stored (cookie.go)
	KProceed               // call (tab to parent): Proceed; empty reply if the browser let the navigation through (neterr.go)
	KRestore               // notify (parent to tab): Restore, a restored session history (restore.go)
	KSessionHistory        // call (parent to tab): empty; reply Restore (Token 0), the tab's session history (restore.go)
	KDisplay               // notify (parent to tab): Display, changed display preferences (display.go)
	KUpload                // call (tab to parent): Upload, a piece of a request body sent ahead (upload.go)
	KChooseFiles           // stream call (tab to parent): ChooseFiles; the stream carries the chosen files (filechooser.go)
	KTextInput             // notify (tab to parent): TextInput, the focused editable for the input method (textinput.go)
	KCaretRect             // notify (tab to parent): CaretRect, where the input method's windows go (textinput.go)
	KSelectSheet           // notify (tab to parent): SelectSheet, a touch <select> list (sheet.go)
	KPickerSheet           // notify (tab to parent): PickerSheet, a touch date/time/color picker (sheet.go)
	KSheetDone             // notify (parent to tab): SheetDone, the user's choice in a sheet (sheet.go)
	KWebSocket             // stream call (tab to parent): WebSocketOpen; the stream carries the handshake, then message records (websocket.go)
	KWebSocketSend         // call (tab to parent): WebSocketSend, a bounded message chunk, answered once taken (websocket.go)
	KWebStorage            // bounded operations on browser-owned storage and coordination
	KStorageWatch          // document event stream
	KLifecycle             // call: bounded busy/memory/activation snapshot
	KConfirmClose          // call: beforeunload, browser requested
	KStopScript            // call: interrupt outside page loop, reply after loop responds
	KStopOOM               // notify: stop this page for memory
	KDiscard               // call: discard safety snapshot
	KDownloadBody          // stream call: browser pulls a transferred response
	KPrivacyRules          // call: document-matched privacy policy, tab to browser
	KPrivacyState          // call: JS state, browser to tab
	KPick                  // call: browser picker operation
	KReloadNotice          // notify: reload notice, tab to browser
	KRefreshPrivacy        // notify: browser filter engine changed
	KCredentials           // bounded browser credential service
	KAccessibility         // notify: browser subscription / tab incremental update
	KAccessibilityAction   // notify: browser action for a subscription and document epoch
	KScreen
	KSpell
	KDrag
	KDropFiles
	KSavePDF
	KDragText
	KHardwarePolicy // bounded document hardware decision; no origin claims
	KMisc
	KBlob
	KTranslateChanged
	KBlobDocument
	KRTC               // browser-owned ICE service
	KInspectDOM        // call: bounded read-only DOM snapshot, selector or context menu ref
	KMarkDOM           // notify: highlight or clear a DOM node
	KBenchEval         // call (parent to tab): a benchmark script, answered with its result; only in a tab started with Init.Bench (bench.go)
	KBenchLoop         // call (parent to tab): the page loop's thread ID in the tab's namespace (u32); only with Init.Bench
	KAccessibilityText // call (parent to tab): bounded text geometry query
	KPrint             // notify or stream call: print and save-page (print.go)
	KFavicon           // notify (tab to parent): a decoded favicon with its document's client ID, PNG-bounded (favicon.go)
	KHistory           // notify (tab to parent): the tab's current session history, Restore with Token 0 (restore.go)
)

// Command ops (KCommand).
const (
	CmdBack           = 1 + iota
	CmdForward        // history
	CmdGoTo           // N: history offset
	CmdReload         //
	CmdStop           //
	CmdFind           // Str: query; Flags: FindBackward, FindNext, FindCase
	CmdStopFind       // Flags: FindSelect (select the active match)
	CmdZoom           // F: device pixel ratio
	CmdRevealEditable // scroll the focused editable into view (a soft keyboard opened)
	CmdAllowSelection // let the user select text the page made unselectable
	CmdCaretBrowsing  // N: 1 on, 0 off
	CmdReloadSetting  // Str: setting reason
	CmdRefreshPassword
	CmdDesktopSite
	CmdReader
	CmdPDFZoom
	CmdRecheckSpelling
	CmdSavePDF
	cmdEnd
)

// Command flags.
const (
	FindBackward = 1 << iota
	FindNext
	FindCase
	FindSelect
)

// Command is a browser command for the tab's page.
type Command struct {
	Op    uint8
	Flags uint8
	N     int64
	F     float64
	Str   string
}

const maxFindQuery = 1024

func EncodeCommand(c Command) []byte {
	var w wire.Writer
	w.U8(c.Op)
	w.U8(c.Flags)
	w.I64(c.N)
	w.F64(c.F)
	w.Str(clip(c.Str, maxFindQuery))
	return w.Out()
}

func DecodeCommand(b []byte) (Command, error) {
	r := wire.NewReader(b)
	c := Command{Op: r.U8(), Flags: r.U8(), N: r.I64(), F: r.F64(), Str: r.Str(maxFindQuery)}
	if r.Done() != nil || c.Op == 0 || c.Op >= cmdEnd || c.Flags >= FindSelect<<1 || c.N < -1000 || c.N > 1000 ||
		c.Op == CmdZoom && !(c.F >= 0.25 && c.F <= 8) {
		return Command{}, ErrBad
	}
	return c, nil
}

// FindResult is the tab's find-in-page progress (engine.FindResult).
type FindResult struct {
	Query         string
	Active, Total int32
	Final, Capped bool
}

func EncodeFind(f FindResult) []byte {
	var w wire.Writer
	w.Str(clip(f.Query, maxFindQuery))
	w.U32(uint32(max(f.Active, 0)))
	w.U32(uint32(max(f.Total, 0)))
	w.Bool(f.Final)
	w.Bool(f.Capped)
	return w.Out()
}

func DecodeFind(b []byte) (FindResult, error) {
	r := wire.NewReader(b)
	f := FindResult{Query: r.Str(maxFindQuery), Active: int32(r.U32()), Total: int32(r.U32()), Final: r.Bool(), Capped: r.Bool()}
	if r.Done() != nil || f.Active < 0 || f.Total < 0 || f.Total > 1<<20 || f.Active > f.Total {
		return FindResult{}, ErrBad
	}
	return f, nil
}

// MaxClipText bounds clipboard text either way (KClipRead, KClipWrite),
// as webapi's clipboard text.
const MaxClipText = 8 << 20

// MaxClipChunk is the most text in one KClipWrite.
const MaxClipChunk = 96 << 10

// EncodeClipChunk is a KClipWrite: final marks the text's last part.
func EncodeClipChunk(text string, final bool) []byte {
	b := make([]byte, 1, 1+len(text))
	if final {
		b[0] = 1
	}
	return append(b, text...)
}

// DecodeClipChunk checks a KClipWrite.
func DecodeClipChunk(b []byte) (text string, final bool, err error) {
	if len(b) < 1 || b[0] > 1 || len(b)-1 > MaxClipChunk {
		return "", false, ErrBad
	}
	return string(b[1:]), b[0] == 1, nil
}

// MaxProcName bounds a process name (KProcName).
const MaxProcName = 64

// DecodeProcName checks a KProcName payload: 1 to MaxProcName bytes of
// printable ASCII (a host name as the browser recorded it).
func DecodeProcName(b []byte) (string, error) {
	if len(b) == 0 || len(b) > MaxProcName {
		return "", ErrBad
	}
	for _, c := range b {
		if c < 0x20 || c > 0x7e {
			return "", ErrBad
		}
	}
	return string(b), nil
}

// EncodeFlag and DecodeFlag carry KVisible and KTrim.
func EncodeFlag(v bool) []byte {
	if v {
		return []byte{1}
	}
	return []byte{0}
}

func DecodeFlag(b []byte) (bool, error) {
	if len(b) != 1 || b[0] > 1 {
		return false, ErrBad
	}
	return b[0] == 1, nil
}

// ErrBad is returned for a message that does not decode.
var ErrBad = errors.New("proto: malformed message")

const (
	maxURL     = 16 << 10
	maxTitle   = 4 << 10
	maxHeaders = 128
	// MaxHeadBytes bounds an encoded response head (it must fit in one
	// wire message with room to spare). A response with larger headers
	// fails in the tab.
	MaxHeadBytes = 96 << 10
	maxBody      = 8 << 20 // request bodies (as broker.Build)
)

// Init starts the page: viewport in device pixels, scale, scripting, and
// the frame layout in the shared memory. It is the first message of a
// session and carries the wire protocol's version.
type Init struct {
	UserAgent string // browser-selected fixed identity, never child-selected

	Widget, Servers string // app ID and newline-separated approved origins
	Online          bool
	W, H            int
	DPR             float64
	Scripting       bool
	Layout          frames.Layout
	// Zone is the browser's IANA time zone name ("" keeps the tab's).
	Zone string
	// MaxTouchPoints: engine.Config.MaxTouchPoints (a touch screen).
	MaxTouchPoints int
	// MobileViewport, PhoneUI: engine.Config's (touch screens: the
	// mobile layout viewport and pinch zoom; the phone chrome).
	MobileViewport, PhoneUI bool
	// Sheets: the browser shows touch form sheets (sheet.go) instead of
	// the page's own <select> popup.
	Sheets bool
	// Display: the display and accessibility preferences (display.go).
	Display Display
	// Bench: a benchmark tab (cmd/perfbench, never the browser): it
	// answers KBenchEval and runs with the benchmark's engine settings
	// (no smooth wheel scrolling, long script time limit).
	Bench bool
	// Sandbox, SandboxAllow: a sandboxed popup's inherited sandboxing
	// flags (engine.Config.Sandbox: the allow-* tokens). The browser
	// enforces them on its side too (broker.Net.Popup).
	Sandbox      bool
	SandboxAllow string
}

// MaxSandboxAllow bounds Init.SandboxAllow.
const MaxSandboxAllow = 1024

// MaxZone bounds a time zone name.
const MaxZone = 64

// Protocol is the version of the browser–tab wire protocol, carried by
// the Init message (the first of a session). The browser and the tab
// binary ship together; the version refuses a mismatch clearly, as the
// Init call's error, instead of failing later on a message that does
// not decode. Bump it whenever a message changes shape.
const Protocol = 1

func validSize(w, h int, dpr float64) bool {
	return w > 0 && h > 0 && w <= 16384 && h <= 16384 && dpr >= 0.25 && dpr <= 8
}

func (m Init) Encode() []byte {
	var w wire.Writer
	w.U32(Protocol)
	w.U32(uint32(m.W))
	w.U32(uint32(m.H))
	w.F64(m.DPR)
	w.Bool(m.Scripting)
	w.Str(clip(m.Zone, MaxZone))
	w.U8(uint8(min(max(m.MaxTouchPoints, 0), platform.MaxTouchPoints)))
	w.Bool(m.MobileViewport)
	w.Bool(m.PhoneUI)
	w.Bool(m.Sheets)
	w.Str(m.Widget)
	w.Bool(m.Online)
	w.Str(m.Servers)
	w.Str(clip(m.UserAgent, 4096))
	w.Bool(m.Bench)
	w.Bool(m.Sandbox)
	allow := m.SandboxAllow
	if len(allow) > MaxSandboxAllow {
		allow = "" // never cut: a cut token could become a valid one
	}
	w.Str(allow)
	m.Display.encode(&w)
	m.Layout.Encode(&w) // last: DecodeLayout ends the message
	return w.Out()
}

// DecodeInit checks the layout against the shared memory size.
func DecodeInit(b []byte, shm int64) (Init, error) {
	r := wire.NewReader(b)
	if v := r.U32(); v != Protocol {
		return Init{}, fmt.Errorf("proto: Init protocol version %d, this tab speaks %d (a browser and tab binary mismatch)", v, Protocol)
	}
	m := Init{W: int(r.U32()), H: int(r.U32()), DPR: r.F64(), Scripting: r.Bool(), Zone: r.Str(MaxZone), MaxTouchPoints: int(r.U8())}
	m.MobileViewport, m.PhoneUI, m.Sheets = r.Bool(), r.Bool(), r.Bool()
	m.Widget, m.Online, m.Servers = r.Str(33), r.Bool(), r.Str(8*270)
	m.UserAgent = r.Str(4096)
	m.Bench = r.Bool()
	m.Sandbox, m.SandboxAllow = r.Bool(), r.Str(MaxSandboxAllow)
	d, dok := decodeDisplay(r)
	m.Display = d
	l, err := frames.DecodeLayout(r, shm)
	if err != nil || !dok || !validSize(m.W, m.H, m.DPR) || l.W != m.W || l.H != m.H || m.MaxTouchPoints > platform.MaxTouchPoints {
		return Init{}, ErrBad
	}
	m.Layout = l
	return m, nil
}

// Resize changes the viewport; the layout is the new frame layout.
type Resize struct {
	W, H   int
	Layout frames.Layout
}

func (m Resize) Encode() []byte {
	var w wire.Writer
	w.U32(uint32(m.W))
	w.U32(uint32(m.H))
	m.Layout.Encode(&w)
	return w.Out()
}

func DecodeResize(b []byte, shm int64) (Resize, error) {
	r := wire.NewReader(b)
	m := Resize{W: int(r.U32()), H: int(r.U32())}
	l, err := frames.DecodeLayout(r, shm)
	if err != nil || !validSize(m.W, m.H, 1) || l.W != m.W || l.H != m.H {
		return Resize{}, ErrBad
	}
	m.Layout = l
	return m, nil
}

// Navigate loads URL as the tab's new top-level document. Token is the
// broker's one-use navigation token for exactly this URL (0 for a URL
// the tab loads without the network, such as about: or data:).
type Navigate struct {
	URL   string
	Token uint64
	// Local, for a browser navigation to a document the tab makes itself
	// (data:, about:blank): the opaque document the browser recorded for
	// it, which its requests go with.
	Local uint64
}

func (m Navigate) Encode() []byte {
	var w wire.Writer
	w.Str(m.URL)
	w.U64(m.Token)
	w.U64(m.Local)
	return w.Out()
}

func DecodeNavigate(b []byte) (Navigate, error) {
	r := wire.NewReader(b)
	m := Navigate{URL: r.Str(maxURL), Token: r.U64(), Local: r.U64()}
	if r.Done() != nil {
		return Navigate{}, ErrBad
	}
	return m, nil
}

// FrameAck returns a frame slot to the tab.
type FrameAck struct {
	Slot int
	Gen  uint64
}

func (m FrameAck) Encode() []byte {
	var w wire.Writer
	w.U8(uint8(m.Slot))
	w.U64(m.Gen)
	return w.Out()
}

func DecodeFrameAck(b []byte) (FrameAck, error) {
	r := wire.NewReader(b)
	m := FrameAck{Slot: int(r.U8()), Gen: r.U64()}
	if r.Done() != nil || m.Slot > 1 || m.Gen == 0 {
		return FrameAck{}, ErrBad
	}
	return m, nil
}

// State is what the browser shows about the tab. The tab reports it, so
// it is a claim: the browser's own record of the document (broker.Docs)
// is the authority for the URL and the origin.
type State struct {
	GPUContexts                                                 uint8 // diagnostic only; conveys no browser authority
	ReaderAvailable, ReaderActive, PDF, LayoutPending, TouchPan bool
	PDFZoom                                                     float64
	PreviewW, PreviewH                                          int
	PreviewTouch                                                bool
	Title                                                       string
	HistoryClient                                               uint64 // broker document that produced Title, or zero
	URL                                                         string
	Loading                                                     bool
	// CanBack, CanForward: the session history allows them.
	CanBack, CanForward bool
	Status              string // link URL under the pointer
	Cursor              uint8  // platform.Cursor
	// Scale, MinScale, MaxScale: the page scale of a mobile viewport
	// and its limits (engine.Page.PageScale); 0 until reported (1).
	Scale, MinScale, MaxScale float64
}

// MaxPageScale bounds the page scale values a tab reports.
const MaxPageScale = 100

// maxCursor bounds State.Cursor (platform.Cursor values are below it).
const maxCursor = 64

// EncodeState adds a sequence number: notifications may be handled out
// of order, and the browser keeps the newest.
func EncodeState(m State, seq uint64) []byte {
	var w wire.Writer
	w.U64(seq)
	w.Str(clip(m.Title, maxTitle))
	w.U64(m.HistoryClient)
	w.Str(clip(m.URL, maxURL))
	w.Bool(m.Loading)
	w.Bool(m.CanBack)
	w.Bool(m.CanForward)
	w.Str(clip(m.Status, maxURL))
	w.U8(m.Cursor)
	w.F64(m.Scale)
	w.F64(m.MinScale)
	w.F64(m.MaxScale)
	w.Bool(m.ReaderAvailable)
	w.Bool(m.ReaderActive)
	w.Bool(m.PDF)
	w.Bool(m.LayoutPending)
	w.Bool(m.TouchPan)
	w.F64(m.PDFZoom)
	w.I64(int64(m.PreviewW))
	w.I64(int64(m.PreviewH))
	w.Bool(m.PreviewTouch)
	w.U8(m.GPUContexts)
	return w.Out()
}

func DecodeState(b []byte) (State, uint64, error) {
	r := wire.NewReader(b)
	seq := r.U64()
	m := State{Title: r.Str(maxTitle), HistoryClient: r.U64(), URL: r.Str(maxURL), Loading: r.Bool()}
	m.CanBack, m.CanForward, m.Status, m.Cursor = r.Bool(), r.Bool(), r.Str(maxURL), r.U8()
	m.Scale, m.MinScale, m.MaxScale = r.F64(), r.F64(), r.F64()
	m.ReaderAvailable, m.ReaderActive, m.PDF, m.LayoutPending, m.TouchPan = r.Bool(), r.Bool(), r.Bool(), r.Bool(), r.Bool()
	m.PDFZoom = r.F64()
	pw, ph := r.I64(), r.I64()
	m.PreviewW, m.PreviewH, m.PreviewTouch = int(pw), int(ph), r.Bool()
	m.GPUContexts = r.U8()
	if m.GPUContexts > 64 {
		return State{}, 0, ErrBad
	}
	if !(m.PDFZoom >= 0 && m.PDFZoom <= 100) || pw < 0 || ph < 0 || pw > 16384 || ph > 16384 {
		return State{}, 0, ErrBad
	}
	scaleOK := func(v float64) bool { return v >= 0 && v <= MaxPageScale } // false for NaN
	if r.Done() != nil || m.Cursor >= maxCursor || !scaleOK(m.Scale) || !scaleOK(m.MinScale) || !scaleOK(m.MaxScale) || m.MinScale > m.MaxScale {
		return State{}, 0, ErrBad
	}
	return m, seq, nil
}

// EncodeFrame announces a frame of the layout set by the epoch-th resize
// (0: Init's layout). A resize reply can overtake earlier frame
// notifications, which the browser then drops by their epoch.
func EncodeFrame(epoch uint32, a frames.Announce) []byte {
	var w wire.Writer
	w.U32(epoch)
	a.Encode(&w)
	return w.Out()
}

func DecodeFrame(b []byte) (uint32, frames.Announce, error) {
	r := wire.NewReader(b)
	epoch := r.U32()
	a, err := frames.DecodeAnnounce(r)
	if err != nil {
		return 0, frames.Announce{}, ErrBad
	}
	return epoch, a, nil
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 { // no cut UTF-8 sequence
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0xC0 {
		s = s[:len(s)-1]
	}
	return s
}

// Input event kinds.
const (
	inMouse = 1 + iota
	inWheel
	inKey
	// touch.go
	inTouch       // a raw touch event, numbered: the tab answers with KTouchAck
	inTap         // a tap the browser recognised
	inTouchScroll // a pan or fling step
	inTouchHold   // HoldTouchScroll: 1 hold, 0 release
	inPinch       // a pinch step: scale change and the fingers' midpoint
	inPinchEnd    // the pinch ended
	inDoubleTap   // a double tap: zoom in or out
	inContextCmd  // a context menu command (menu.go)
	inTSelMove    // a touch selection handle moves
	inTSelCmd     // a command on the touch selection
	inTSelClear   // the touch selection ends
	inLongPress   // a long press, numbered: the tab answers with KLongPressAck
	// textinput.go
	inComposition // an input method's composition (preedit)
	inTextEdit    // a soft keyboard's edit by offset
	inFocus       // the window gained or lost the focus
)

const (
	maxKeyText         = 256
	maxCompositionText = 4 << 10 // an input method's preedit
	maxEditOffset      = 1 << 30 // UTF-16 offsets of a soft keyboard's edits
)

// EncodeInput encodes the input events a tab accepts (mouse, wheel,
// key); it returns nil for any other event.
func EncodeInput(ev platform.Event) []byte {
	var w wire.Writer
	switch e := ev.(type) {
	case platform.MouseEvent:
		w.U8(inMouse)
		w.I64(int64(e.X))
		w.I64(int64(e.Y))
		w.U8(uint8(e.Button))
		w.U8(uint8(e.Buttons))
		w.U32(uint32(e.Mods))
		w.U8(uint8(e.Kind))
		w.F64(e.DX) // relative motion while the pointer is locked
		w.F64(e.DY)
	case platform.WheelEvent:
		w.U8(inWheel)
		w.I64(int64(e.X))
		w.I64(int64(e.Y))
		w.F64(e.DX)
		w.F64(e.DY)
		w.U8(uint8(e.DeltaMode))
		w.U32(uint32(e.Mods))
		w.Bool(e.Precise)
		w.U8(uint8(e.Phase))
	case platform.KeyEvent:
		if len(e.Key) > maxKeyText || len(e.Code) > maxKeyText || len(e.Text) > maxKeyText {
			return nil
		}
		w.U8(inKey)
		w.Str(e.Key)
		w.Str(e.Code)
		w.Str(e.Text)
		w.U32(uint32(e.Mods))
		w.Bool(e.Down)
		w.Bool(e.Repeat)
	case platform.CompositionEvent:
		if len(e.Text) > maxCompositionText || e.Cursor < 0 || e.Cursor > len(e.Text) {
			return nil
		}
		w.U8(inComposition)
		w.U8(uint8(e.Kind))
		w.Str(e.Text)
		w.U32(uint32(e.Cursor))
	case platform.TextEditEvent:
		w.U8(inTextEdit)
		w.U8(uint8(e.Kind))
		for _, v := range []int{e.Start, e.End, e.Before, e.After} {
			w.U32(uint32(min(max(v, 0), maxEditOffset)))
		}
	case platform.FocusEvent:
		w.U8(inFocus)
		w.Bool(e.Focused)
	default:
		return nil
	}
	return w.Out()
}

// DecodeInput decodes one input event; coordinates are bounded to the
// frame size limit.
func DecodeInput(b []byte) (platform.Event, error) {
	r := wire.NewReader(b)
	coord := func() int {
		v := r.I64()
		if v < -16384 || v > 32768 {
			return -1 << 20
		}
		return int(v)
	}
	var ev platform.Event
	switch r.U8() {
	case inMouse:
		e := platform.MouseEvent{X: coord(), Y: coord(), Button: int(r.U8()), Buttons: int(r.U8()), Mods: platform.Mods(r.U32()), Kind: platform.MouseKind(r.U8()), DX: r.F64(), DY: r.F64()}
		if e.X == -1<<20 || e.Y == -1<<20 || e.Button > platform.ButtonForward || e.Buttons > 31 || e.Kind > platform.MouseLeave ||
			!(e.DX > -1e6 && e.DX < 1e6) || !(e.DY > -1e6 && e.DY < 1e6) {
			return nil, ErrBad
		}
		ev = e
	case inWheel:
		e := platform.WheelEvent{X: coord(), Y: coord(), DX: r.F64(), DY: r.F64(), DeltaMode: int(r.U8()), Mods: platform.Mods(r.U32()), Precise: r.Bool(), Phase: platform.WheelPhase(r.U8())}
		if e.X == -1<<20 || e.Y == -1<<20 || !(e.DX > -1e6 && e.DX < 1e6) || !(e.DY > -1e6 && e.DY < 1e6) || e.DeltaMode > platform.DeltaPage || e.Phase > platform.WheelPhaseMomentumEnded {
			return nil, ErrBad
		}
		ev = e
	case inKey:
		ev = platform.KeyEvent{Key: r.Str(maxKeyText), Code: r.Str(maxKeyText), Text: r.Str(maxKeyText), Mods: platform.Mods(r.U32()), Down: r.Bool(), Repeat: r.Bool()}
	case inComposition:
		e := platform.CompositionEvent{Kind: platform.CompositionKind(r.U8()), Text: r.Str(maxCompositionText), Cursor: int(r.U32())}
		if e.Kind > platform.CompositionEnd || e.Cursor < 0 || e.Cursor > len(e.Text) {
			return nil, ErrBad
		}
		ev = e
	case inTextEdit:
		e := platform.TextEditEvent{Kind: platform.TextEditKind(r.U8())}
		vs := [4]int{}
		for i := range vs {
			vs[i] = int(r.U32())
			if vs[i] < 0 || vs[i] > maxEditOffset {
				return nil, ErrBad
			}
		}
		e.Start, e.End, e.Before, e.After = vs[0], vs[1], vs[2], vs[3]
		if e.Kind > platform.TextEditFocusPrevious {
			return nil, ErrBad
		}
		ev = e
	case inFocus:
		ev = platform.FocusEvent{Focused: r.Bool()}
	default:
		return nil, ErrBad
	}
	if r.Done() != nil {
		return nil, ErrBad
	}
	return ev, nil
}

func encodeHeader(w *wire.Writer, h http.Header) {
	n := 0
	for _, vs := range h {
		n += len(vs)
	}
	w.U32(uint32(n))
	for k, vs := range h {
		for _, v := range vs {
			w.Str(k)
			w.Str(v)
		}
	}
}

// SecretResponseHeader reports whether a response header is the
// browser's own and never reaches a tab: cookies (the Fetch standard's
// forbidden response header names; HttpOnly ones included), which the
// browser's loader stores itself.
func SecretResponseHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "Set-Cookie", "Set-Cookie2":
		return true
	}
	return false
}

// encodeResponseHeader is encodeHeader without the secret headers.
func encodeResponseHeader(w *wire.Writer, h http.Header) {
	clean := make(http.Header, len(h))
	for k, vs := range h {
		if !SecretResponseHeader(k) {
			clean[k] = vs
		}
	}
	encodeHeader(w, clean)
}

func decodeHeader(r *wire.Reader, max int) http.Header {
	n := int(r.U32())
	if n > max {
		r.Count(-1) // poisons the reader
		return nil
	}
	h := http.Header{}
	for range n {
		k := r.Str(1024)
		v := r.Str(64 << 10)
		h[k] = append(h[k], v) // the key as sent: canonical form is the sender's business
	}
	return h
}

// EncodeRequest encodes a tab's network request.
func EncodeRequest(q broker.NetRequest) []byte {
	var w wire.Writer
	w.U64(uint64(q.Client))
	w.Str(q.URL)
	w.Str(q.Method)
	encodeHeader(&w, q.Header)
	w.Bytes(q.Body)
	w.U8(uint8(q.Dest))
	w.Str(q.Mode)
	w.Str(q.Credentials)
	w.U8(uint8(q.Redirect))
	w.U64(uint64(q.FrameParent))
	w.U64(q.NavToken)
	if q.TaintedOrigin {
		w.U8(1)
	} else {
		w.U8(0)
	}
	w.U64(uint64(q.Replaces))
	if q.UpgradeInsecure {
		w.U8(1)
	} else {
		w.U8(0)
	}
	w.U64(q.Upload)
	w.Bool(q.Reload)
	w.Bool(q.FormSubmit)
	return w.Out()
}

// DecodeRequest decodes a tab's network request; broker.Build checks
// what it asks for.
func DecodeRequest(b []byte) (broker.NetRequest, error) {
	r := wire.NewReader(b)
	q := broker.NetRequest{Client: broker.DocID(r.U64()), URL: r.Str(maxURL), Method: r.Str(32)}
	q.Header = decodeHeader(r, maxHeaders)
	q.Body = r.Bytes(maxBody)
	q.Dest = netload.Destination(r.U8())
	q.Mode = r.Str(32)
	q.Credentials = r.Str(32)
	q.Redirect = netload.RedirectMode(r.U8())
	q.FrameParent = broker.DocID(r.U64())
	q.NavToken = r.U64()
	switch r.U8() {
	case 0:
	case 1:
		q.TaintedOrigin = true
	default:
		return broker.NetRequest{}, ErrBad
	}
	q.Replaces = broker.DocID(r.U64())
	switch r.U8() {
	case 0:
	case 1:
		q.UpgradeInsecure = true
	default:
		return broker.NetRequest{}, ErrBad
	}
	q.Upload = r.U64()
	q.Reload = r.Bool()
	q.FormSubmit = r.Bool()
	if r.Done() != nil || q.Upload != 0 && len(q.Body) != 0 {
		return broker.NetRequest{}, ErrBad
	}
	return q, nil
}

// Head is a response as the tab first sees it. The stream of a KFetch
// call carries a 4-byte little-endian head length, the encoded head,
// then the body: with Complete, the whole body (the response had no
// stream); otherwise the bytes after resp.Body, which then holds the
// first bytes (MIME and encoding sniffing, netload.FetchStream).
//
// EncodeHead returns nil if the head is over MaxHeadBytes; resp.Body is
// encoded only if !complete.
func EncodeHead(resp *netload.Response, complete bool) []byte {
	var w wire.Writer
	w.U64(resp.Client)
	urlStr := func(u *url.URL) string {
		if u == nil {
			return ""
		}
		return u.String()
	}
	w.Str(urlStr(resp.URL))
	list := resp.URLList
	if len(list) > 32 {
		list = list[len(list)-32:]
	}
	w.U32(uint32(len(list)))
	for _, u := range list {
		w.Str(urlStr(u))
	}
	w.U32(uint32(resp.Status))
	w.Str(resp.StatusText)
	encodeResponseHeader(&w, resp.Header) // never cookies, whatever the caller did
	w.Str(resp.ContentType)
	w.Str(resp.Charset)
	w.Str(resp.MIMEType.Type)
	w.Str(resp.MIMEType.Subtype)
	w.U32(uint32(len(resp.MIMEType.Params)))
	for _, p := range resp.MIMEType.Params {
		w.Str(p.Name)
		w.Str(p.Value)
	}
	w.Bool(resp.Redirected)
	w.Bool(resp.FromCache)
	w.Bool(resp.NoSniff)
	w.Str(resp.Proto)
	w.U8(uint8(resp.AddressSpace))
	w.Str(resp.Method)
	w.Str(resp.Referrer)
	w.Bool(complete)
	if complete {
		w.Bytes(nil)
	} else {
		w.Bytes(resp.Body)
	}
	b := w.Out()
	if len(b) > MaxHeadBytes {
		return nil
	}
	return b
}

// DecodeHead decodes a response head (in the tab: from the parent).
func DecodeHead(b []byte) (resp *netload.Response, complete bool, err error) {
	if len(b) > MaxHeadBytes {
		return nil, false, ErrBad
	}
	r := wire.NewReader(b)
	resp = &netload.Response{Client: r.U64()}
	parse := func(s string) *url.URL {
		if s == "" {
			return nil
		}
		u, err := url.Parse(s)
		if err != nil {
			r.Count(-1)
		}
		return u
	}
	resp.URL = parse(r.Str(maxURL))
	n := int(r.U32())
	if n > 32 {
		return nil, false, ErrBad
	}
	for range n {
		resp.URLList = append(resp.URLList, parse(r.Str(maxURL)))
	}
	resp.Status = int(r.U32())
	resp.StatusText = r.Str(256)
	resp.Header = decodeHeader(r, 1024)
	resp.ContentType = r.Str(1024)
	resp.Charset = r.Str(256)
	resp.MIMEType.Type = r.Str(256)
	resp.MIMEType.Subtype = r.Str(256)
	np := int(r.U32())
	if np > 64 {
		return nil, false, ErrBad
	}
	for range np {
		resp.MIMEType.Params = append(resp.MIMEType.Params, netload.MIMEParam{Name: r.Str(256), Value: r.Str(1024)})
	}
	resp.Redirected = r.Bool()
	resp.FromCache = r.Bool()
	resp.NoSniff = r.Bool()
	resp.Proto = r.Str(32)
	resp.AddressSpace = netload.AddressSpace(r.U8())
	resp.Method = r.Str(32)
	resp.Referrer = r.Str(maxURL)
	complete = r.Bool()
	resp.Body = r.Bytes(MaxHeadBytes)
	if r.Done() != nil || resp.URL == nil || resp.Status < 100 || resp.Status > 999 || strings.ContainsAny(resp.StatusText, "\r\n") || complete && len(resp.Body) > 0 {
		return nil, false, ErrBad
	}
	return resp, complete, nil
}

// EncodeFrameGone encodes one discarded frame document, a fixed eight bytes.
func EncodeFrameGone(id uint64) []byte {
	var w wire.Writer
	w.U64(id)
	return w.Out()
}

func DecodeFrameGone(b []byte) (uint64, error) {
	r := wire.NewReader(b)
	id := r.U64()
	if r.Done() != nil {
		return 0, ErrBad
	}
	return id, nil
}
