package engine

import (
	"browser/dom"
	"browser/platform"
	"browser/webapi"
)

// MouseDetail is the Detail of trusted mouse, pointer and wheel events the
// engine dispatches (coordinates in CSS px).
type MouseDetail struct {
	ClientX, ClientY float64
	PageX, PageY     float64
	ScreenX, ScreenY float64
	OffsetX, OffsetY float64
	MovementX        float64
	MovementY        float64
	Button           int
	Buttons          int
	Detail           int // click count
	Ctrl, Shift      bool
	Alt, Meta        bool
	PointerType      string // pointer events: "mouse"
	PointerID        int
	IsPrimary        bool
	// wheel
	DeltaX, DeltaY, DeltaZ float64
	DeltaMode              int
}

// KeyDetail is the Detail of trusted keyboard events.
type KeyDetail struct {
	Key, Code   string
	Location    int
	Repeat      bool
	Ctrl, Shift bool
	Alt, Meta   bool
	CharCode    int
	KeyCode     int
	IsComposing bool // keys consumed by an input method ("Process")
}

// InputDetail is the Detail of beforeinput/input events.
type InputDetail struct {
	InputType   string
	Data        string
	HasData     bool
	IsComposing bool
	Transfer    *webapi.DragData // dataTransfer (insertFromPaste in contenteditable)
}

// HashDetail is the Detail of hashchange events.
type HashDetail struct{ OldURL, NewURL string }

// FocusDetail is the Detail of focus events (RelatedTarget is on the event).
type FocusDetail struct{}

// AdaptEvent, if set (by the webapi glue), converts the engine's Detail
// structs into the representation the script window expects. It is called
// right before every trusted dispatch.
var AdaptEvent func(ev *dom.Event)

func (ds *docState) dispatch(target *dom.Node, ev *dom.Event) bool {
	if ds.unloaded {
		return false
	}
	ev.IsTrusted = true
	ds.maybeNotifyActivation(ev) // before dispatch (HTML activation notification)
	key := ""
	if kd, isKey := ev.Detail.(*KeyDetail); isKey && ev.Type == "keydown" {
		key = kd.Key
	}
	middleDown := false
	if md, isMouse := ev.Detail.(*MouseDetail); isMouse && md.Button == 1 && (ev.Type == "mousedown" || ev.Type == "pointerdown") {
		middleDown = true
	}
	if AdaptEvent != nil {
		AdaptEvent(ev)
	}
	ok := true
	ds.p.safely("dispatch "+ev.Type, func() { ok = ds.win.DispatchEvent(target, ev) })
	if middleDown && ev.DefaultPrevented() {
		ds.p.plat.middle = nil // preventDefault() on middle mousedown suppresses PRIMARY paste
	}
	ds.smilTrigger(target, ev.Type, key) // SMIL event-based begin/end (smil.go)
	if ds.ipage != nil {
		ds.ipageEvent(target, ev, key) // internal page channel (internalchannel.go)
	}
	return ok && !ev.DefaultPrevented()
}

func modsDetail(m platform.Mods) (ctrl, shift, alt, meta bool) {
	return m.Ctrl(), m.Shift(), m.Alt(), m.Meta()
}

func mouseEvent(typ string, bubbles, cancelable bool, d *MouseDetail, iface string) *dom.Event {
	ev := dom.NewEvent(typ, bubbles, cancelable)
	ev.Composed = true
	ev.Interface = iface
	ev.Detail = d
	return ev
}

var keyCodes = map[string]int{
	"Backspace": 8, "Tab": 9, "Enter": 13, "Shift": 16, "Control": 17, "Alt": 18, "Pause": 19, "CapsLock": 20,
	"Escape": 27, " ": 32, "PageUp": 33, "PageDown": 34, "End": 35, "Home": 36, "ArrowLeft": 37,
	"ArrowUp": 38, "ArrowRight": 39, "ArrowDown": 40, "Insert": 45, "Delete": 46, "Meta": 91,
	"F1": 112, "F2": 113, "F3": 114, "F4": 115, "F5": 116, "F6": 117, "F7": 118, "F8": 119, "F9": 120,
	"F10": 121, "F11": 122, "F12": 123, ";": 186, "=": 187, ",": 188, "-": 189, ".": 190, "/": 191,
	"`": 192, "[": 219, "\\": 220, "]": 221, "'": 222,
}

func legacyKeyCode(key string) int {
	if c, ok := keyCodes[key]; ok {
		return c
	}
	if len(key) == 1 {
		c := key[0]
		if c >= 'a' && c <= 'z' {
			return int(c - 32)
		}
		if c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			return int(c)
		}
	}
	return 0
}

func keyEvent(typ string, k platform.KeyEvent) *dom.Event {
	ev := dom.NewEvent(typ, true, true)
	ev.Composed = true
	ev.Interface = "KeyboardEvent"
	d := &KeyDetail{Key: k.Key, Code: k.Code, Repeat: k.Repeat, KeyCode: legacyKeyCode(k.Key)}
	d.Ctrl, d.Shift, d.Alt, d.Meta = modsDetail(k.Mods)
	if k.Key == "Process" {
		d.KeyCode, d.IsComposing = 229, true // key consumed by an IME
	}
	if typ == "keypress" {
		r := []rune(k.Text)
		if len(r) > 0 {
			d.CharCode = int(r[0])
			d.KeyCode = int(r[0])
		}
		if k.Key == "Enter" {
			d.CharCode, d.KeyCode = 13, 13
		}
	}
	ev.Detail = d
	return ev
}
