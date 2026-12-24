package tui

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestTUIReadOnlyClick: Enter on a read-only field clicks it (date and
// passenger pickers open from one) instead of only refusing to edit.
func TestTUIReadOnlyClick(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!DOCTYPE html><title>ro</title><body>
<input readonly value="Choose your dates" onclick="document.getElementById('cal').hidden = false">
<p id=cal hidden>Calendar open</p></body>`))
	}))
	defer srv.Close()
	r := startTUI(t, srv.URL+"/", 80, 16)
	r.waitText("Choose your dates")
	r.ft.send(keyDown)
	r.waitText("text field")
	r.ft.send(keyEnter)
	r.waitText("Calendar open")
}
