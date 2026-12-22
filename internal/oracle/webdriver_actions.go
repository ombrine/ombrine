//go:build linux

package oracle

import (
	"fmt"
	"math"
)

// webdriverActions converts resolved input actions into WebDriver input
// sources (the "actions" array of classic POST /session/{id}/actions and
// of BiDi input.performActions; both use the same action objects). Every
// action is one tick: its source performs it while the other sources
// pause, so the order is kept and held modifier keys apply to the pointer
// actions between their keyDown and keyUp. The remote end counts clicks
// itself (ClickCount is not sent). Text insertion has no WebDriver
// equivalent.
func webdriverActions(acts []inputAction) ([]map[string]any, error) {
	var ptr, key, wheel []map[string]any
	usePtr, useKey, useWheel := false, false, false
	pause := map[string]any{"type": "pause"}
	ix := func(v float64) int { return int(math.Round(v)) }
	for _, a := range acts {
		var p, k, w map[string]any = pause, pause, pause
		switch a.Kind {
		case "move":
			p = map[string]any{"type": "pointerMove", "x": ix(a.X), "y": ix(a.Y), "origin": "viewport", "duration": 0}
			usePtr = true
		case "down":
			p = map[string]any{"type": "pointerDown", "button": a.Button}
			usePtr = true
		case "up":
			p = map[string]any{"type": "pointerUp", "button": a.Button}
			usePtr = true
		case "wheel":
			w = map[string]any{"type": "scroll", "x": ix(a.X), "y": ix(a.Y), "deltaX": ix(a.DX), "deltaY": ix(a.DY), "origin": "viewport", "duration": 0}
			useWheel = true
		case "keydown":
			k = map[string]any{"type": "keyDown", "value": a.Key.WD}
			useKey = true
		case "keyup":
			k = map[string]any{"type": "keyUp", "value": a.Key.WD}
			useKey = true
		default:
			return nil, fmt.Errorf("webdriver: %s: %w", a.Kind, errStepUnsupported)
		}
		ptr, key, wheel = append(ptr, p), append(key, k), append(wheel, w)
	}
	var out []map[string]any
	if usePtr {
		out = append(out, map[string]any{"type": "pointer", "id": "oracle-mouse", "parameters": map[string]any{"pointerType": "mouse"}, "actions": ptr})
	}
	if useKey {
		out = append(out, map[string]any{"type": "key", "id": "oracle-keyboard", "actions": key})
	}
	if useWheel {
		out = append(out, map[string]any{"type": "wheel", "id": "oracle-wheel", "actions": wheel})
	}
	return out, nil
}
