//go:build linux

package oracle

import (
	"context"
	"encoding/json"
	"strings"
)

// event handles a DevTools event for this tab (reader goroutine).
func (t *Tab) event(method string, params json.RawMessage) {
	switch method {
	case "Runtime.exceptionThrown":
		var p struct {
			ExceptionDetails struct {
				ExceptionID int64  `json:"exceptionId"`
				Text        string `json:"text"`
				URL         string `json:"url"`
				Exception   *struct {
					Description string `json:"description"`
				} `json:"exception"`
			} `json:"exceptionDetails"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		d := p.ExceptionDetails
		msg := d.Text
		if d.Exception != nil && d.Exception.Description != "" {
			msg += " " + firstLine(d.Exception.Description)
		}
		t.emu.Lock()
		if len(t.exceptions) < 100 {
			t.exceptions = append(t.exceptions, cdpException{id: d.ExceptionID, text: msg})
		}
		t.emu.Unlock()
	case "Runtime.exceptionRevoked":
		// a rejection that got a handler later
		var p struct {
			ExceptionID int64 `json:"exceptionId"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		t.emu.Lock()
		for i, e := range t.exceptions {
			if e.id == p.ExceptionID {
				t.exceptions = append(t.exceptions[:i], t.exceptions[i+1:]...)
				break
			}
		}
		t.emu.Unlock()
	}
}

// ProtocolErrors returns the uncaught exceptions Chromium reported.
func (t *Tab) ProtocolErrors() []string {
	t.emu.Lock()
	defer t.emu.Unlock()
	var out []string
	for _, e := range t.exceptions {
		out = append(out, e.text)
	}
	return out
}

// Activate is a no-op: every tab has emulated focus
// (Emulation.setFocusEmulationEnabled), so parallel tabs do not steal it
// from each other.
func (t *Tab) Activate(ctx context.Context) error { return nil }

// SupportsStep: CDP can do every step kind.
func (t *Tab) SupportsStep(string) bool { return true }

func cdpMods(m int) int {
	out := 0
	if m&modAlt != 0 {
		out |= 1
	}
	if m&modCtrl != 0 {
		out |= 2
	}
	if m&modMeta != 0 {
		out |= 4
	}
	if m&modShift != 0 {
		out |= 8
	}
	return out
}

func cdpButton(b int) string {
	switch b {
	case 1:
		return "middle"
	case 2:
		return "right"
	}
	return "left"
}

// heldButton names a held button for mouseMoved (drags).
func heldButton(buttons int) string {
	switch {
	case buttons&1 != 0:
		return "left"
	case buttons&2 != 0:
		return "right"
	case buttons&4 != 0:
		return "middle"
	}
	return "none"
}

// Dispatch sends input with Input.dispatchMouseEvent / dispatchKeyEvent /
// insertText. Each call returns after the renderer handled the event.
func (t *Tab) Dispatch(ctx context.Context, acts []inputAction) error {
	for _, a := range acts {
		var method string
		var p map[string]any
		switch a.Kind {
		case "move":
			method = "Input.dispatchMouseEvent"
			p = map[string]any{"type": "mouseMoved", "x": a.X, "y": a.Y, "button": heldButton(a.Buttons), "buttons": a.Buttons, "modifiers": cdpMods(a.Mods)}
		case "down", "up":
			method = "Input.dispatchMouseEvent"
			typ := "mousePressed"
			if a.Kind == "up" {
				typ = "mouseReleased"
			}
			p = map[string]any{"type": typ, "x": a.X, "y": a.Y, "button": cdpButton(a.Button), "buttons": a.Buttons, "clickCount": a.ClickCount, "modifiers": cdpMods(a.Mods)}
		case "wheel":
			method = "Input.dispatchMouseEvent"
			p = map[string]any{"type": "mouseWheel", "x": a.X, "y": a.Y, "deltaX": a.DX, "deltaY": a.DY, "button": "none", "buttons": a.Buttons, "modifiers": cdpMods(a.Mods)}
		case "keydown", "keyup":
			method = "Input.dispatchKeyEvent"
			k := a.Key
			p = map[string]any{"key": k.Key, "code": k.Code, "windowsVirtualKeyCode": k.VK, "nativeVirtualKeyCode": k.VK, "modifiers": cdpMods(a.Mods)}
			if a.Kind == "keyup" {
				p["type"] = "keyUp"
			} else {
				text := k.Text
				if a.Mods&(modCtrl|modAlt|modMeta) != 0 {
					text = "" // shortcuts insert nothing
				}
				if text != "" {
					p["type"] = "keyDown"
					p["text"] = text
					p["unmodifiedText"] = strings.ToLower(text)
				} else {
					p["type"] = "rawKeyDown"
				}
			}
		case "insert":
			method = "Input.insertText"
			p = map[string]any{"text": a.Text}
		default:
			continue
		}
		if err := t.call(ctx, method, p, nil); err != nil {
			return err
		}
	}
	return nil
}
