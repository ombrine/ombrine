//go:build linux

package wpt

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode"

	"browser/engine"
	"browser/platform"
)

type engineDoc = engine.Doc

// testdriver.js automation: the server replaces
// /resources/testdriver-vendor.js with vendorJS, which implements
// test_driver_internal.click, send_keys and action_sequence by sending
// the request to the runner over the console channel; the runner turns it
// into trusted input (engine.Page.SendInput) and resolves the promise.
// Other testdriver commands keep testdriver.js's "not implemented"
// rejections. Only the top-level browsing context is supported.

func vendorJS(token string) string {
	tok, _ := json.Marshal(token)
	return `(function(){
var T=` + string(tok) + `,con=console,log=console.log,J=JSON.stringify;
var pending={},n=0;
Object.defineProperty(window,'__wptTD',{value:function(id,err){var p=pending[id];if(!p)return;delete pending[id];if(err)p[1](new Error(err));else p[0]();}});
function send(cmd){return new Promise(function(res,rej){var id=++n;pending[id]=[res,rej];cmd.id=id;log.call(con,T+'td:'+J(cmd).split('%').join('\\u0025'));});}
function center(el){var r=el.getClientRects()[0]||el.getBoundingClientRect();var x=Math.max(0,r.left),y=Math.max(0,r.top),x2=Math.min(innerWidth,r.right),y2=Math.min(innerHeight,r.bottom);return[Math.floor((x+x2)/2),Math.floor((y+y2)/2)];}
var ti=window.test_driver_internal;if(!ti)return;
ti.in_automation=true;
ti.click=function(el,c){return send({a:'click',x:c.x,y:c.y});};
ti.send_keys=function(el,keys){if(document.activeElement!==el&&el.focus)el.focus();return send({a:'keys',keys:String(keys)});};
ti.action_sequence=function(actions,ctx){
  if(ctx&&ctx!==window)return Promise.reject(new Error('action_sequence in another context is not supported'));
  var out=(actions||[]).map(function(src){return{type:src.type,id:src.id,parameters:src.parameters,actions:(src.actions||[]).map(function(a){
    var b=Object.assign({},a);
    if(b.origin&&typeof b.origin==='object'){var c=center(b.origin);b.x=(b.x||0)+c[0];b.y=(b.y||0)+c[1];b.origin='viewport';}
    return b;})};});
  return send({a:'actions',actions:out});
};
ti.set_permission=function(){return Promise.resolve();};
})();
`
}

type tdCommand struct {
	ID      int        `json:"id"`
	A       string     `json:"a"`
	X       float64    `json:"x"`
	Y       float64    `json:"y"`
	Keys    string     `json:"keys"`
	Actions []tdSource `json:"actions"`
}

type tdSource struct {
	Type       string     `json:"type"`
	ID         string     `json:"id"`
	Parameters any        `json:"parameters"`
	Actions    []tdAction `json:"actions"`
}

type tdAction struct {
	Type     string  `json:"type"`
	Duration float64 `json:"duration"`
	X        float64 `json:"x"`
	Y        float64 `json:"y"`
	Origin   any     `json:"origin"`
	Button   int     `json:"button"`
	Value    string  `json:"value"`
	DeltaX   float64 `json:"deltaX"`
	DeltaY   float64 `json:"deltaY"`
}

// webdriverKeys maps WebDriver's private-use key code points to DOM key
// and code values.
var webdriverKeys = map[rune][2]string{
	'\uE003': {"Backspace", "Backspace"}, '\uE004': {"Tab", "Tab"}, '\uE005': {"Clear", ""},
	'\uE006': {"Enter", "NumpadEnter"}, '\uE007': {"Enter", "Enter"}, '\uE008': {"Shift", "ShiftLeft"},
	'\uE009': {"Control", "ControlLeft"}, '\uE00A': {"Alt", "AltLeft"}, '\uE00B': {"Pause", "Pause"},
	'\uE00C': {"Escape", "Escape"}, '\uE00D': {" ", "Space"}, '\uE00E': {"PageUp", "PageUp"},
	'\uE00F': {"PageDown", "PageDown"}, '\uE010': {"End", "End"}, '\uE011': {"Home", "Home"},
	'\uE012': {"ArrowLeft", "ArrowLeft"}, '\uE013': {"ArrowUp", "ArrowUp"}, '\uE014': {"ArrowRight", "ArrowRight"},
	'\uE015': {"ArrowDown", "ArrowDown"}, '\uE016': {"Insert", "Insert"}, '\uE017': {"Delete", "Delete"},
	'\uE03D': {"Meta", "MetaLeft"}, '\uE050': {"Shift", "ShiftRight"}, '\uE051': {"Control", "ControlRight"},
	'\uE052': {"Alt", "AltRight"}, '\uE053': {"Meta", "MetaRight"},
}

func keyFor(r rune) (key, code string) {
	if k, ok := webdriverKeys[r]; ok {
		return k[0], k[1]
	}
	key = string(r)
	switch {
	case r >= 'a' && r <= 'z':
		code = "Key" + string(unicode.ToUpper(r))
	case r >= 'A' && r <= 'Z':
		code = "Key" + string(r)
	case r >= '0' && r <= '9':
		code = "Digit" + string(r)
	case r == ' ':
		code = "Space"
	}
	return
}

// tdState tracks pressed modifiers and pointer state across commands.
type tdState struct {
	mods    platform.Mods
	x, y    int
	buttons int
}

func modFor(key string) platform.Mods {
	switch key {
	case "Shift":
		return platform.ModShift
	case "Control":
		return platform.ModCtrl
	case "Alt":
		return platform.ModAlt
	case "Meta":
		return platform.ModMeta
	}
	return 0
}

func (s *session) keyEvent(r rune, down bool) {
	key, code := keyFor(r)
	if m := modFor(key); m != 0 {
		if down {
			s.td.mods |= m
		} else {
			s.td.mods &^= m
		}
	}
	ev := platform.KeyEvent{Key: key, Code: code, Mods: s.td.mods, Down: down}
	if down && len([]rune(key)) == 1 {
		ev.Text = key
		if s.td.mods&platform.ModShift != 0 {
			ev.Text = strings.ToUpper(key)
			ev.Key = ev.Text
		}
	}
	s.p.SendInput(ev)
}

func buttonsBit(b int) int {
	switch b {
	case 0:
		return platform.ButtonsLeft
	case 1:
		return platform.ButtonsMiddle
	case 2:
		return platform.ButtonsRight
	}
	return 0
}

// handleTD performs a testdriver command (on its own goroutine) and
// resolves the page's promise.
func (s *session) handleTD(payload string) {
	s.tdMu.Lock()
	defer s.tdMu.Unlock()
	if s.closed.Load() {
		return
	}
	var c tdCommand
	if err := json.Unmarshal([]byte(payload), &c); err != nil {
		return
	}
	errMsg := ""
	switch c.A {
	case "click":
		x, y := int(c.X), int(c.Y)
		s.p.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove, Mods: s.td.mods})
		s.p.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft, Mods: s.td.mods})
		s.p.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft, Mods: s.td.mods})
		s.td.x, s.td.y = x, y
	case "keys":
		n := 0
		for _, r := range c.Keys {
			if n++; n > 10000 {
				break
			}
			if r == '\uE000' { // NULL: release modifiers
				for _, m := range []rune{'\uE008', '\uE009', '\uE00A', '\uE03D'} {
					s.keyEvent(m, false)
				}
				continue
			}
			key, _ := keyFor(r)
			if modFor(key) != 0 {
				// A modifier in send_keys toggles it on until NULL/the end.
				s.keyEvent(r, s.td.mods&modFor(key) == 0)
				continue
			}
			s.keyEvent(r, true)
			s.keyEvent(r, false)
		}
		for _, m := range []rune{'\uE008', '\uE009', '\uE00A', '\uE03D'} {
			if k, _ := keyFor(m); s.td.mods&modFor(k) != 0 {
				s.keyEvent(m, false)
			}
		}
	case "actions":
		errMsg = s.runActions(c.Actions)
	default:
		errMsg = "testdriver command " + c.A + " not supported by the Go runner"
	}
	// Let the input tasks run before the promise resolves.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	s.p.Do(ctx, func(*engineDoc) {})
	cancel()
	arg := "null"
	if errMsg != "" {
		b, _ := json.Marshal(errMsg)
		arg = string(b)
	}
	s.p.Eval("window.__wptTD&&window.__wptTD(" + strconv.Itoa(c.ID) + "," + arg + ")")
}

func (s *session) runActions(srcs []tdSource) string {
	ticks := 0
	for _, src := range srcs {
		ticks = max(ticks, len(src.Actions))
	}
	ticks = min(ticks, 1000)
	for i := 0; i < ticks; i++ {
		pause := 0.0
		for _, src := range srcs {
			if i >= len(src.Actions) {
				continue
			}
			a := src.Actions[i]
			switch a.Type {
			case "pause":
				pause = max(pause, a.Duration)
			case "keyDown", "keyUp":
				for _, r := range a.Value {
					s.keyEvent(r, a.Type == "keyDown")
					break
				}
			case "pointerMove":
				x, y := int(a.X), int(a.Y)
				if o, ok := a.Origin.(string); ok && o == "pointer" {
					x, y = s.td.x+x, s.td.y+y
				}
				s.td.x, s.td.y = x, y
				s.p.SendInput(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove, Buttons: s.td.buttons, Mods: s.td.mods})
				pause = max(pause, a.Duration)
			case "pointerDown":
				s.td.buttons |= buttonsBit(a.Button)
				s.p.SendInput(platform.MouseEvent{X: s.td.x, Y: s.td.y, Kind: platform.MouseDown, Button: a.Button, Buttons: s.td.buttons, Mods: s.td.mods})
			case "pointerUp":
				s.td.buttons &^= buttonsBit(a.Button)
				s.p.SendInput(platform.MouseEvent{X: s.td.x, Y: s.td.y, Kind: platform.MouseUp, Button: a.Button, Buttons: s.td.buttons, Mods: s.td.mods})
			case "scroll":
				s.p.SendInput(platform.WheelEvent{X: int(a.X), Y: int(a.Y), DX: a.DeltaX, DY: a.DeltaY, DeltaMode: platform.DeltaPixel, Mods: s.td.mods})
			}
		}
		if pause > 0 {
			time.Sleep(time.Duration(min(pause, 5000)) * time.Millisecond)
		}
	}
	return ""
}
