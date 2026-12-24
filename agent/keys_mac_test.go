package agent

import (
	"testing"

	"browser/platform"
)

// On darwin the engine uses the macOS bindings: ControlOrMeta is ⌘ and
// the caret goes to the end with ⌘↓ (Ctrl+End does nothing there, so
// browser_type typed over the focus selection: found on Apple Silicon).
func TestMacKeyBindings(t *testing.T) {
	old := macKeys
	defer func() { macKeys = old }()
	for _, mac := range []bool{false, true} {
		macKeys = mac
		ks, err := parseKeyCombo("ControlOrMeta+a")
		if err != nil {
			t.Fatal(err)
		}
		want, end := platform.ModCtrl, keySpec{key: "End", code: "End", mods: platform.ModCtrl}
		if mac {
			want, end = platform.ModMeta, keySpec{key: "ArrowDown", code: "ArrowDown", mods: platform.ModMeta}
		}
		if ks.mods != want {
			t.Errorf("mac=%v: ControlOrMeta+a mods %v, want %v", mac, ks.mods, want)
		}
		if got := docEndKey(); got != end {
			t.Errorf("mac=%v: docEndKey %+v, want %+v", mac, got, end)
		}
	}
}
