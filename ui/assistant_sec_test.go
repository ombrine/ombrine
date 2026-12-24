package ui

import (
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"browser/engine"
)

// TestAssistantNoScopesPersist: turning every permission off in the
// settings section is stored as "none": reopening the section shows
// every box unticked, and the next assistant run offers the model no
// browser tool (2026-12-24 security audit, A1: an empty set came back
// as the defaults).
func TestAssistantNoScopesPersist(t *testing.T) {
	fm := &fakeModel{}
	fm.steps = []func(string) string{func(string) string { return fakeText("OK.") }}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	prof := h.b.prof
	c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
	assistSettingsAction(c, url.Values{"op": {"scopes"}}) // every box unticked
	if sc := readAssistSettings(prof.Prefs()); len(sc.AgentScopes()) != 0 {
		t.Fatalf("scopes after unticking everything: %v (prefs %s)", sc.AgentScopes(), prof.Prefs().Extra(assistPrefsKey))
	}
	html := string(renderAssistSettings(c))
	if regexp.MustCompile(`name="scope"[^>]*checked`).MatchString(html) {
		t.Error("a permission box is ticked after reopening the settings")
	}
	h.typeAssist("What is on this page?")
	h.key("Enter", "", 0)
	h.waitFor("answer", func() bool {
		ch := h.assistChat()
		return len(ch) > 0 && ch[len(ch)-1].text == "OK." && !h.assistRunning()
	})
	fm.mu.Lock()
	defer fm.mu.Unlock()
	if len(fm.bodies) != 1 {
		t.Fatalf("%d model requests", len(fm.bodies))
	}
	for _, tool := range []string{"browser_snapshot", "browser_click", "browser_tabs", "page_find"} {
		if strings.Contains(fm.bodies[0], `"`+tool+`"`) {
			t.Errorf("tool %s offered with no permissions", tool)
		}
	}
}
