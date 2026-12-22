//go:build linux

package oracle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Step is one real input step of an "interact" case. Do selects the
// action; the other fields are its arguments:
//
//	move        pointer to a point
//	down, up    press / release a button at a point (default left)
//	click       move + down + up            (dblclick, tripleclick: 2/3 clicks)
//	wheel       wheel scroll by dx, dy CSS px at a point
//	key         press and release one key (Key: DOM key value, Mods held)
//	type        press and release a key per character of Text
//	insert      commit Text without key events (IME-less text insertion;
//	            CDP Input.insertText; not available over WebDriver)
//	tab         press Tab N times (default 1; with Mods ["Shift"] backwards)
//	frames      wait for N animation frames
//	wait        wait Ms milliseconds
//	until       wait until the JS condition Cond is truthy
//
// A point is Sel (a CSS selector: the element's border box, viewport
// coordinates) plus At [dx, dy] relative to the box's top-left corner
// (default: the box centre), or At alone: absolute viewport coordinates.
// Frame (a CSS selector for an iframe) makes Sel resolve inside that
// same-origin frame's document, offset by the frame's content box.
type Step struct {
	Do     string    `json:"do"`
	Sel    string    `json:"sel,omitempty"`
	Frame  string    `json:"frame,omitempty"`
	At     []float64 `json:"at,omitempty"`
	Button string    `json:"button,omitempty"` // left (default), middle, right
	DX     float64   `json:"dx,omitempty"`
	DY     float64   `json:"dy,omitempty"`
	Key    string    `json:"key,omitempty"`
	Mods   []string  `json:"mods,omitempty"` // Shift, Control, Alt, Meta
	Text   string    `json:"text,omitempty"`
	N      int       `json:"n,omitempty"`
	Ms     int       `json:"ms,omitempty"`
	Cond   string    `json:"cond,omitempty"`
	Note   string    `json:"note,omitempty"`
}

func (s *Step) pointer() bool {
	switch s.Do {
	case "move", "down", "up", "click", "dblclick", "tripleclick", "wheel":
		return true
	}
	return false
}

// validate checks one step.
func (s *Step) validate() error {
	switch s.Do {
	case "move", "down", "up", "click", "dblclick", "tripleclick", "wheel":
		if s.Sel == "" && len(s.At) != 2 {
			return fmt.Errorf("%s needs sel and/or at [x, y]", s.Do)
		}
		if s.At != nil && len(s.At) != 2 {
			return fmt.Errorf("%s: at needs [x, y]", s.Do)
		}
		if s.Frame != "" && s.Sel == "" {
			return fmt.Errorf("%s: frame needs sel", s.Do)
		}
		if s.Do == "wheel" && s.DX == 0 && s.DY == 0 {
			return fmt.Errorf("wheel needs dx or dy")
		}
		switch s.Button {
		case "", "left", "middle", "right":
		default:
			return fmt.Errorf("bad button %q", s.Button)
		}
	case "key":
		if s.Key == "" {
			return fmt.Errorf("key needs key")
		}
		if _, ok := lookupKey(s.Key); !ok {
			return fmt.Errorf("unknown key %q", s.Key)
		}
	case "type", "insert":
		if s.Text == "" {
			return fmt.Errorf("%s needs text", s.Do)
		}
		if s.Do == "type" {
			for _, r := range s.Text {
				if _, ok := lookupKey(string(r)); !ok {
					return fmt.Errorf("type: no key for %q", r)
				}
			}
		}
	case "tab":
		if s.N < 0 || s.N > 50 {
			return fmt.Errorf("tab: n out of range")
		}
	case "frames":
		if s.N < 1 || s.N > 120 {
			return fmt.Errorf("frames needs n in 1..120")
		}
	case "wait":
		if s.Ms < 1 || s.Ms > 5000 {
			return fmt.Errorf("wait needs ms in 1..5000")
		}
	case "until":
		if s.Cond == "" {
			return fmt.Errorf("until needs cond")
		}
	default:
		return fmt.Errorf("unknown step %q", s.Do)
	}
	for _, m := range s.Mods {
		if modBit(m) == 0 {
			return fmt.Errorf("bad modifier %q", m)
		}
	}
	return nil
}

// Modifier bits of inputAction.Mods.
const (
	modShift = 1 << iota
	modCtrl
	modAlt
	modMeta
)

func modBit(name string) int {
	switch name {
	case "Shift":
		return modShift
	case "Control":
		return modCtrl
	case "Alt":
		return modAlt
	case "Meta":
		return modMeta
	}
	return 0
}

var modKeys = []struct {
	bit  int
	name string
}{{modShift, "Shift"}, {modCtrl, "Control"}, {modAlt, "Alt"}, {modMeta, "Meta"}}

// inputAction is one resolved low-level input event in viewport CSS px
// (DPR is 1 everywhere, so CSS px are device px).
type inputAction struct {
	Kind       string // move, down, up, wheel, keydown, keyup, insert
	X, Y       float64
	Button     int // DOM button: 0 left, 1 middle, 2 right
	Buttons    int // DOM buttons bitmask held after the event
	ClickCount int // for down/up (CDP needs it; others count themselves)
	DX, DY     float64
	Key        keyInfo
	Text       string // insert
	Mods       int
}

// keyInfo describes one key for the drivers.
type keyInfo struct {
	Key  string // DOM key value ("a", "A", "Enter")
	Code string // DOM code ("KeyA", "Enter")
	VK   int    // Windows virtual key code (CDP)
	Text string // text the key inserts ("" for non-printing keys)
	WD   string // WebDriver key value (the character or a PUA code point)
}

var namedKeys = map[string]keyInfo{
	"Enter":      {Key: "Enter", Code: "Enter", VK: 13, Text: "\r", WD: "\ue007"},
	"Tab":        {Key: "Tab", Code: "Tab", VK: 9, WD: "\ue004"},
	"Backspace":  {Key: "Backspace", Code: "Backspace", VK: 8, WD: "\ue003"},
	"Delete":     {Key: "Delete", Code: "Delete", VK: 46, WD: "\ue017"},
	"Escape":     {Key: "Escape", Code: "Escape", VK: 27, WD: "\ue00c"},
	"ArrowLeft":  {Key: "ArrowLeft", Code: "ArrowLeft", VK: 37, WD: "\ue012"},
	"ArrowUp":    {Key: "ArrowUp", Code: "ArrowUp", VK: 38, WD: "\ue013"},
	"ArrowRight": {Key: "ArrowRight", Code: "ArrowRight", VK: 39, WD: "\ue014"},
	"ArrowDown":  {Key: "ArrowDown", Code: "ArrowDown", VK: 40, WD: "\ue015"},
	"Home":       {Key: "Home", Code: "Home", VK: 36, WD: "\ue011"},
	"End":        {Key: "End", Code: "End", VK: 35, WD: "\ue010"},
	"PageUp":     {Key: "PageUp", Code: "PageUp", VK: 33, WD: "\ue00e"},
	"PageDown":   {Key: "PageDown", Code: "PageDown", VK: 34, WD: "\ue00f"},
	"Shift":      {Key: "Shift", Code: "ShiftLeft", VK: 16, WD: "\ue008"},
	"Control":    {Key: "Control", Code: "ControlLeft", VK: 17, WD: "\ue009"},
	"Alt":        {Key: "Alt", Code: "AltLeft", VK: 18, WD: "\ue00a"},
	"Meta":       {Key: "Meta", Code: "MetaLeft", VK: 91, WD: "\ue03d"},
	" ":          {Key: " ", Code: "Space", VK: 32, Text: " ", WD: " "},
	"Space":      {Key: " ", Code: "Space", VK: 32, Text: " ", WD: " "},
}

// US layout punctuation: key → (code, vk, shifted).
var punct = map[rune]struct {
	code    string
	vk      int
	shifted bool
}{
	'-': {"Minus", 189, false}, '_': {"Minus", 189, true},
	'=': {"Equal", 187, false}, '+': {"Equal", 187, true},
	'[': {"BracketLeft", 219, false}, '{': {"BracketLeft", 219, true},
	']': {"BracketRight", 221, false}, '}': {"BracketRight", 221, true},
	';': {"Semicolon", 186, false}, ':': {"Semicolon", 186, true},
	'\'': {"Quote", 222, false}, '"': {"Quote", 222, true},
	',': {"Comma", 188, false}, '<': {"Comma", 188, true},
	'.': {"Period", 190, false}, '>': {"Period", 190, true},
	'/': {"Slash", 191, false}, '?': {"Slash", 191, true},
	'\\': {"Backslash", 220, false}, '|': {"Backslash", 220, true},
	'`': {"Backquote", 192, false}, '~': {"Backquote", 192, true},
	'!': {"Digit1", 49, true}, '@': {"Digit2", 50, true}, '#': {"Digit3", 51, true},
	'$': {"Digit4", 52, true}, '%': {"Digit5", 53, true}, '^': {"Digit6", 54, true},
	'&': {"Digit7", 55, true}, '*': {"Digit8", 56, true}, '(': {"Digit9", 57, true},
	')': {"Digit0", 48, true},
}

// lookupKey maps a DOM key value (named key or one printable US-layout
// character) to its description. Characters outside the US layout are
// not typable (use an insert step).
func lookupKey(k string) (keyInfo, bool) {
	if ki, ok := namedKeys[k]; ok {
		return ki, true
	}
	if utf8.RuneCountInString(k) != 1 {
		return keyInfo{}, false
	}
	r, _ := utf8.DecodeRuneInString(k)
	switch {
	case r >= 'a' && r <= 'z':
		return keyInfo{Key: k, Code: "Key" + strings.ToUpper(k), VK: int(r - 'a' + 'A'), Text: k, WD: k}, true
	case r >= 'A' && r <= 'Z':
		return keyInfo{Key: k, Code: "Key" + k, VK: int(r), Text: k, WD: k}, true
	case r >= '0' && r <= '9':
		return keyInfo{Key: k, Code: "Digit" + k, VK: int(r), Text: k, WD: k}, true
	}
	if p, ok := punct[r]; ok {
		return keyInfo{Key: k, Code: p.code, VK: p.vk, Text: k, WD: k}, true
	}
	return keyInfo{}, false
}

// needsShift reports whether typing the character needs Shift on a US
// layout (the drivers hold Shift for it).
func (k keyInfo) needsShift() bool {
	if len(k.Text) != 1 {
		return false
	}
	r := rune(k.Text[0])
	if r >= 'A' && r <= 'Z' {
		return true
	}
	if p, ok := punct[r]; ok {
		return p.shifted
	}
	return false
}

// inputDriver is the engine-specific part of running steps.
type inputDriver interface {
	// evalJSON evaluates a JS expression and returns its JSON text.
	evalJSON(ctx context.Context, expr string) (string, error)
	// dispatch sends resolved actions in order and returns once the
	// engine has received them.
	dispatch(ctx context.Context, acts []inputAction) error
	// supports reports whether the driver can perform the step kind
	// (WebDriver has no IME-less text insertion).
	supports(do string) bool
}

// errStepUnsupported marks a case the engine cannot run (second-opinion
// engines only); it is reported as "n/a", not as a failure.
var errStepUnsupported = errors.New("step not supported by this driver")

// rectExpr returns a JS expression for the viewport border box of sel
// (inside frame, if set) as [x, y, w, h].
func rectExpr(frame, sel string) string {
	return `(function(F,S){var d=document,ox=0,oy=0;if(F){var f=d.querySelector(F);if(!f)throw new Error('no frame matches '+F);` +
		`var fr=f.getBoundingClientRect(),cs=getComputedStyle(f);ox=fr.left+parseFloat(cs.borderLeftWidth)+parseFloat(cs.paddingLeft);` +
		`oy=fr.top+parseFloat(cs.borderTopWidth)+parseFloat(cs.paddingTop);d=f.contentDocument;if(!d)throw new Error('frame not same-origin');}` +
		`var e=d.querySelector(S);if(!e)throw new Error('no element matches '+S);var r=e.getBoundingClientRect();` +
		`return [r.left+ox,r.top+oy,r.width,r.height];})(` + jsString(frame) + `,` + jsString(sel) + `)`
}

// resolvePoint returns the viewport point of a pointer step.
func resolvePoint(ctx context.Context, d inputDriver, s *Step) (float64, float64, error) {
	if s.Sel == "" {
		return s.At[0], s.At[1], nil
	}
	raw, err := d.evalJSON(ctx, rectExpr(s.Frame, s.Sel))
	if err != nil {
		return 0, 0, fmt.Errorf("resolve %s: %v", s.Sel, err)
	}
	var r []float64
	if err := json.Unmarshal([]byte(raw), &r); err != nil || len(r) != 4 {
		return 0, 0, fmt.Errorf("resolve %s: bad rect %s", s.Sel, raw)
	}
	if s.At != nil {
		return r[0] + s.At[0], r[1] + s.At[1], nil
	}
	return r[0] + r[2]/2, r[1] + r[3]/2, nil
}

func buttonNum(b string) (num, bits int) {
	switch b {
	case "middle":
		return 1, 4
	case "right":
		return 2, 2
	}
	return 0, 1
}

// pointerState tracks what is held between steps.
type pointerState struct {
	x, y    float64
	buttons int
}

// expandStep turns one step into low-level actions (pointer steps need
// the resolved point).
func expandStep(s *Step, x, y float64, ps *pointerState) []inputAction {
	mods := 0
	for _, m := range s.Mods {
		mods |= modBit(m)
	}
	var acts []inputAction
	pressMods := func() {
		for _, mk := range modKeys {
			if mods&mk.bit != 0 {
				ki := namedKeys[mk.name]
				acts = append(acts, inputAction{Kind: "keydown", Key: ki, Mods: mods})
			}
		}
	}
	releaseMods := func() {
		for i := len(modKeys) - 1; i >= 0; i-- {
			mk := modKeys[i]
			if mods&mk.bit != 0 {
				ki := namedKeys[mk.name]
				acts = append(acts, inputAction{Kind: "keyup", Key: ki, Mods: mods &^ mk.bit})
			}
		}
	}
	btn, bit := buttonNum(s.Button)
	switch s.Do {
	case "move":
		acts = append(acts, inputAction{Kind: "move", X: x, Y: y, Buttons: ps.buttons, Mods: mods})
	case "down":
		pressMods()
		acts = append(acts, inputAction{Kind: "move", X: x, Y: y, Buttons: ps.buttons, Mods: mods})
		ps.buttons |= bit
		acts = append(acts, inputAction{Kind: "down", X: x, Y: y, Button: btn, Buttons: ps.buttons, ClickCount: 1, Mods: mods})
		releaseMods()
	case "up":
		pressMods()
		acts = append(acts, inputAction{Kind: "move", X: x, Y: y, Buttons: ps.buttons, Mods: mods})
		ps.buttons &^= bit
		acts = append(acts, inputAction{Kind: "up", X: x, Y: y, Button: btn, Buttons: ps.buttons, ClickCount: 1, Mods: mods})
		releaseMods()
	case "click", "dblclick", "tripleclick":
		n := map[string]int{"click": 1, "dblclick": 2, "tripleclick": 3}[s.Do]
		pressMods()
		acts = append(acts, inputAction{Kind: "move", X: x, Y: y, Buttons: ps.buttons, Mods: mods})
		for i := 1; i <= n; i++ {
			acts = append(acts, inputAction{Kind: "down", X: x, Y: y, Button: btn, Buttons: ps.buttons | bit, ClickCount: i, Mods: mods})
			acts = append(acts, inputAction{Kind: "up", X: x, Y: y, Button: btn, Buttons: ps.buttons, ClickCount: i, Mods: mods})
		}
		releaseMods()
	case "wheel":
		acts = append(acts, inputAction{Kind: "move", X: x, Y: y, Buttons: ps.buttons, Mods: mods})
		acts = append(acts, inputAction{Kind: "wheel", X: x, Y: y, DX: s.DX, DY: s.DY, Buttons: ps.buttons, Mods: mods})
	case "key":
		ki, _ := lookupKey(s.Key)
		pressMods()
		acts = append(acts, inputAction{Kind: "keydown", Key: ki, Mods: mods}, inputAction{Kind: "keyup", Key: ki, Mods: mods})
		releaseMods()
	case "tab":
		n := s.N
		if n == 0 {
			n = 1
		}
		pressMods()
		ki := namedKeys["Tab"]
		for i := 0; i < n; i++ {
			acts = append(acts, inputAction{Kind: "keydown", Key: ki, Mods: mods}, inputAction{Kind: "keyup", Key: ki, Mods: mods})
		}
		releaseMods()
	case "type":
		for _, r := range s.Text {
			ki, _ := lookupKey(string(r))
			m := mods
			if ki.needsShift() && m&modShift == 0 {
				sh := namedKeys["Shift"]
				acts = append(acts, inputAction{Kind: "keydown", Key: sh, Mods: modShift})
				acts = append(acts, inputAction{Kind: "keydown", Key: ki, Mods: modShift}, inputAction{Kind: "keyup", Key: ki, Mods: modShift})
				acts = append(acts, inputAction{Kind: "keyup", Key: sh})
				continue
			}
			acts = append(acts, inputAction{Kind: "keydown", Key: ki, Mods: m}, inputAction{Kind: "keyup", Key: ki, Mods: m})
		}
	case "insert":
		acts = append(acts, inputAction{Kind: "insert", Text: s.Text})
	}
	if len(acts) > 0 {
		last := acts[len(acts)-1]
		if last.Kind == "move" || last.Kind == "down" || last.Kind == "up" || last.Kind == "wheel" {
			ps.x, ps.y = last.X, last.Y
		}
	}
	return acts
}

// stepSettleJS arms a flag that flips after two animation frames and a
// task, i.e. once the engine has handled the input, run rAF callbacks
// and rendered; stepSettledCond polls it.
const stepSettleJS = `(function(){var w=window;if(!Object.getOwnPropertyDescriptor(w,'__oracleStep'))Object.defineProperty(w,'__oracleStep',{value:{n:0,done:0},writable:false});` +
	`var s=w.__oracleStep,id=++s.n;requestAnimationFrame(function(){requestAnimationFrame(function(){setTimeout(function(){s.done=id;},0);});});return id;})()`

// runSteps performs the case's steps on one engine. After every step it
// waits for two animation frames and a task.
func runSteps(ctx context.Context, d inputDriver, steps []Step) error {
	var ps pointerState
	for i := range steps {
		s := &steps[i]
		if !d.supports(s.Do) {
			return fmt.Errorf("step %d (%s): %w", i, s.Do, errStepUnsupported)
		}
		var err error
		switch s.Do {
		case "wait":
			select {
			case <-time.After(time.Duration(s.Ms) * time.Millisecond):
			case <-ctx.Done():
				return ctx.Err()
			}
		case "until":
			err = pollTrue(ctx, fmt.Sprintf("step %d until", i), d.evalJSON, s.Cond, 10*time.Second)
		case "frames":
			err = waitFrames(ctx, d, s.N)
		default:
			var x, y float64
			if s.pointer() {
				x, y, err = resolvePoint(ctx, d, s)
				if err != nil {
					return fmt.Errorf("step %d (%s): %v", i, s.Do, err)
				}
			}
			acts := expandStep(s, x, y, &ps)
			err = d.dispatch(ctx, acts)
		}
		if err != nil {
			return fmt.Errorf("step %d (%s): %w", i, s.Do, err)
		}
		if err := waitFrames(ctx, d, 2); err != nil {
			return fmt.Errorf("after step %d (%s): %w", i, s.Do, err)
		}
	}
	return nil
}

// waitFrames waits for n animation frames (plus a task) in the page.
func waitFrames(ctx context.Context, d inputDriver, n int) error {
	for k := 0; k < (n+1)/2; k++ {
		raw, err := d.evalJSON(ctx, stepSettleJS)
		if err != nil {
			return err
		}
		id := strings.TrimSpace(raw)
		if err := pollTrue(ctx, "frames", d.evalJSON, "window.__oracleStep.done>="+id, 10*time.Second); err != nil {
			return err
		}
	}
	return nil
}
