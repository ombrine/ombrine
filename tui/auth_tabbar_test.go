package tui

import (
	"strings"
	"testing"

	"browser/engine"
	"browser/tui/vt"
)

func TestBackgroundAuthPromptTabBarMarker(t *testing.T) {
	scr := vt.NewScreen(nil, 80, 24, vt.Colors16)
	t1 := newTabState()
	t1.title = "Active"
	t2 := newTabState()
	t2.title = "Secret"
	a := &app{
		tabState: t1,
		tabs:     []*tabState{t1, t2},
		scr:      scr,
		cols:     80,
		rows:     24,
	}
	d := &jsDialog{
		kind:  "auth",
		title: "Sign in",
		auth:  &authFields{tab: t2, req: engine.AuthRequest{Origin: "https://secret.example"}},
		reply: make(chan engine.DialogResult, 1),
	}
	a.showAuthDialog(d)

	a.drawTabBar()
	var row strings.Builder
	for x := 0; x < 80; x++ {
		row.WriteRune(scr.Get(x, 1).R)
	}
	bar := row.String()
	if !strings.Contains(bar, "! ") || !strings.Contains(bar, "Secret") {
		t.Fatalf("tab bar lacks background auth prompt marker: %q", bar)
	}

	// Dropping the auth prompt clears the marker.
	a.dropAuthDialog(d)
	scr.Clear()
	a.drawTabBar()
	row.Reset()
	for x := 0; x < 80; x++ {
		row.WriteRune(scr.Get(x, 1).R)
	}
	if strings.Contains(row.String(), "! ") {
		t.Fatalf("tab bar kept auth marker after prompt dropped: %q", row.String())
	}
}
