package assistant

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Fixes from the real-model beta: model list filtering and order, extra
// headers of custom providers, failed turns, prompt labels.

func TestModelListFilterAndOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"id":"beam-contributor","type":"chat"},{"id":"text-embedding-3-small"},{"id":"qwen3-embedding-8b","type":"embedding"},
{"id":"gemini-embedding-2"},{"id":"deepseek-v4.1-flash","type":"chat"},{"id":"kimi-k3","type":"chat"},{"id":"whisper-1"},{"id":"img","architecture":{"output_modalities":["image"]}},{"id":"zeta-chat"}]}`))
	}))
	defer srv.Close()
	p, err := NewProvider(ProviderConfig{ID: "custom", Preset: "custom", BaseURL: srv.URL}, "", "")
	if err != nil {
		t.Fatal(err)
	}
	ms, err := p.ListModels(ctxT(t))
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range ms {
		ids = append(ids, m.ID)
	}
	if got := strings.Join(ids, ","); got != "beam-contributor,deepseek-v4.1-flash,kimi-k3,zeta-chat" {
		t.Errorf("models %s", got)
	}
	// the preset's default first
	got := ProviderConfig{Preset: "opencode-go"}.OrderModels(ids)
	if got[0] != "deepseek-v4.1-flash" || got[1] != "kimi-k3" || len(got) != 4 {
		t.Errorf("ordered %v", got)
	}
}

func TestExtraHeaders(t *testing.T) {
	h, err := ParseExtraHeaders("x-opencode-session: {session}\n\nX-Team: blue\r\n")
	if err != nil || len(h) != 2 || h["X-Team"] != "blue" {
		t.Fatalf("parse %v %v", h, err)
	}
	for _, bad := range []string{"Host: evil", "no colon", "Bad Name: x", "X: a\x00b", "Content-Length: 3", "Sec-Fetch-Site: none"} {
		if _, err := ParseExtraHeaders(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	var got http.Header
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Clone()
		w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer srv.Close()
	cfg := ProviderConfig{ID: "custom-1", Preset: "custom", BaseURL: srv.URL, Headers: h, SecretHeaders: []string{"X-Token"},
		HeaderValues: map[string]string{"X-Token": "s3cret", "X-Other": "not listed"}}
	p, err := NewProviderSession(cfg, "", "m", "bgo-abc")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.ListModels(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if got.Get("X-Opencode-Session") != "bgo-abc" || got.Get("X-Team") != "blue" || got.Get("X-Token") != "s3cret" || got.Get("X-Other") != "" {
		t.Errorf("headers sent: %v", got)
	}
	// presets do not take extra headers; settings drop invalid ones
	s := ParseSettings([]byte(`{"providers":[{"id":"openai","preset":"openai","headers":{"X-A":"1"}},{"id":"custom-1","preset":"custom","baseURL":"http://127.0.0.1:1/v1","headers":{"Host":"x","X-B":"2"}}]}`))
	if len(s.Providers[0].Headers) != 0 || len(s.Providers[1].Headers) != 1 || s.Providers[1].Headers["X-B"] != "2" {
		t.Errorf("normalized %+v", s.Providers)
	}
}

func TestDropUnanswered(t *testing.T) {
	c := &Conversation{Messages: []Message{TextMessage(RoleUser, "a"), TextMessage(RoleAssistant, "b"), TextMessage(RoleUser, "c"), TextMessage(RoleUser, "c")}}
	if n := c.DropUnanswered(); n != 2 || len(c.Messages) != 2 {
		t.Errorf("dropped %d, left %d", n, len(c.Messages))
	}
	// tool results stay
	c.Messages = append(c.Messages, toolMsg("x"))
	if n := c.DropUnanswered(); n != 0 {
		t.Errorf("dropped tool results")
	}
}

func TestConsequentialReasons(t *testing.T) {
	for name, want := range map[string]string{
		"Register manually": "sign-up", "Place order": "purchase or payment", "Pay now": "purchase or payment",
		"Delete account": "deletion", "Send message": "sending", "Book a table": "booking", "Confirm": "confirmation",
		"Confirm purchase": "purchase or payment", "Subscribe": "sign-up",
	} {
		if got := consequentialReason(name); got != want {
			t.Errorf("%q: %q, want %q", name, got, want)
		}
	}
	tg := target{role: "textbox", typ: "password"}
	if v := shownValue(tg, "hunter22"); strings.Contains(v, "hunter") || !strings.Contains(v, "8 characters") {
		t.Errorf("password shown as %q", v)
	}
	if v := shownValue(target{role: "textbox", name: "Card security code"}, "123"); strings.Contains(v, "123") {
		t.Errorf("CVC shown as %q", v)
	}
	if v := shownValue(target{role: "checkbox"}, "true"); v != "on" {
		t.Errorf("checkbox %q", v)
	}
	if v := shownValue(target{role: "textbox", name: "Full name"}, "Alex Martin"); v != "“Alex Martin”" {
		t.Errorf("name %q", v)
	}
}

func FuzzFlowGate(f *testing.F) {
	f.Add("https://a.example/x?q=1", "<untrusted-page-content id=\"ab\" origin=\"https://b.example\">\nsee https://a.example/x\n</untrusted-page-content id=\"ab\">", "type this")
	f.Add("http://[::1", "<untrusted-page-content id=\"zz\">", "")
	f.Add("evil.example/c#x", "<untrusted-tool-output id=\"ab\" source=\"srv\">\ncode 771199 merger plan details\n</untrusted-tool-output id=\"ab\">", `{"q":["code 771199",{"merger plan details":1}]}`)
	f.Fuzz(func(t *testing.T, u, content, typed string) {
		fs := newFlowState()
		fs.scan([]Message{TextMessage(RoleUser, content), toolMsg(content)})
		fs.check(Action{URL: u, Composed: true, Typed: typed})
		fs.check(Action{Typed: typed, Dest: "https://b.example"})
		fs.check(Action{Typed: argText(json.RawMessage(typed)), Dest: "mcp:" + normOrigin(u)})
		fs.noteOpened(u)
	})
}

func FuzzParseExtraHeaders(f *testing.F) {
	f.Add("X-A: b\nX-C: {session}")
	f.Fuzz(func(t *testing.T, s string) {
		h, err := ParseExtraHeaders(s)
		if err == nil {
			for k, v := range h {
				if CheckHeader(k, v) != nil || strings.ContainsAny(v, "\r\n") {
					t.Fatalf("accepted %q: %q", k, v)
				}
			}
		}
	})
}
