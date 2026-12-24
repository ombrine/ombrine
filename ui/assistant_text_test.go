package ui

import (
	"testing"

	"browser/assistant"
)

// The UI's messages for the assistant's action texts have the English
// templates as their sources, and cover every key.
func TestAssistTextMsgsMatchTemplates(t *testing.T) {
	for _, k := range assistant.TextKeys() {
		if k == "plain" || k == "role" {
			continue // rendered without a message
		}
		m, ok := assistTextMsgs[k]
		if !ok {
			t.Errorf("assistant text %q has no message (assistant_text.go)", k)
			continue
		}
		if m.Src != assistant.TextTemplate(k) {
			t.Errorf("%s: source %q, assistant's template %q", k, m.Src, assistant.TextTemplate(k))
		}
	}
	for k := range assistTextMsgs {
		if assistant.TextTemplate(k) == "" {
			t.Errorf("message for unknown assistant text %q", k)
		}
	}
}

// In English the confirmation shows the assistant's own strings.
func TestAssistTextEnglish(t *testing.T) {
	a := assistant.Action{Title: "Open https://a.example/", Lines: []string{"x"}}
	assistTranslateAction(&a)
	if a.Title != "Open https://a.example/" || a.Lines[0] != "x" {
		t.Errorf("%+v", a)
	}
	if got := assistSummary("failed: boom"); got != "failed: boom" {
		t.Errorf("summary %q", got)
	}
}
