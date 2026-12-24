package ui

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/assistant"
	"browser/engine"
	"browser/platform"
	"browser/profile"
)

// AI assistant side panel tests: a scripted fake OpenAI-compatible model
// drives the real panel, loop, confirmation and browser tools of a
// headless window. BROWSERGO_AGENT_SHOTS saves screenshots (light, dark).

// fakeModel serves Chat Completions streams from a script: each request
// gets the next step (a function of the request body).
type fakeModel struct {
	mu     sync.Mutex
	steps  []func(body string) string // returns the SSE payload
	n      int
	bodies []string
	auth   []string
}

func (f *fakeModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
		http.NotFound(w, r)
		return
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
	f.mu.Lock()
	f.bodies = append(f.bodies, string(b))
	f.auth = append(f.auth, r.Header.Get("Authorization")+"|"+r.Header.Get("Cookie"))
	var step func(string) string
	if f.n < len(f.steps) {
		step = f.steps[f.n]
	}
	f.n++
	f.mu.Unlock()
	if step == nil {
		http.Error(w, `{"error":{"message":"no more steps"}}`, 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	io.WriteString(w, step(string(b)))
}

func sseChunks(chunks ...any) string {
	var sb strings.Builder
	for _, c := range chunks {
		j, _ := json.Marshal(c)
		sb.WriteString("data: " + string(j) + "\n\n")
	}
	sb.WriteString("data: [DONE]\n\n")
	return sb.String()
}

func fakeToolCall(id, name, args string) string {
	return sseChunks(
		map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"role": "assistant",
			"tool_calls": []any{map[string]any{"index": 0, "id": id, "type": "function", "function": map[string]any{"name": name, "arguments": ""}}}}}}},
		map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{
			"tool_calls": []any{map[string]any{"index": 0, "function": map[string]any{"arguments": args}}}}}}},
		map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "tool_calls"}}},
	)
}

func fakeText(parts ...string) string {
	var cs []any
	for _, p := range parts {
		cs = append(cs, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{"content": p}}}})
	}
	cs = append(cs, map[string]any{"choices": []any{map[string]any{"index": 0, "delta": map[string]any{}, "finish_reason": "stop"}}},
		map[string]any{"choices": []any{}, "usage": map[string]any{"prompt_tokens": 1200, "completion_tokens": 40}})
	return sseChunks(cs...)
}

const assistTestPage = `<!doctype html><title>Pizza order</title>
<h1>Pizza order</h1><p>Today's special: Quattro Formaggi.</p>
<label>Your name <input id="name"></label>
<button id="go" onclick="document.title=document.getElementById('out').textContent='Hello, '+document.getElementById('name').value+'!'">Greet me</button>
<p id="out"></p>`

// assistSetup configures a custom provider at srv and opens the panel.
func assistSetup(t *testing.T, h *tabsHarness, modelURL string) {
	t.Helper()
	s := assistant.Settings{Providers: []assistant.ProviderConfig{{ID: "custom", Preset: "custom", Name: "Fake model",
		BaseURL: modelURL + "/v1", API: assistant.APIOpenAI, Models: []string{"fake-1", "fake-2"}}}, DefaultProvider: "custom"}
	if err := writeAssistSettings(h.b.prof.Prefs(), s); err != nil {
		t.Fatal(err)
	}
	// the shortcut opens and focuses the panel
	h.key("y", "Y", accelMod()|platform.ModShift)
	h.waitFor("panel open", func() bool { return h.b.as.open && h.b.as.focus })
}

func (h *tabsHarness) assistChat() []chatItem {
	var out []chatItem
	h.b.as.mu.Lock()
	for _, it := range h.b.as.chat {
		out = append(out, *it)
	}
	h.b.as.mu.Unlock()
	return out
}

func (h *tabsHarness) clickAssist(name string) {
	h.t.Helper()
	var x, y int
	h.on(func() {
		l := h.b.assistLayout(h.b.painter(nil))
		var r = map[string]func() (float64, float64){
			"allow": func() (float64, float64) { return l.allow.Min.X + l.allow.W()/2, l.allow.Min.Y + l.allow.H()/2 },
			"deny":  func() (float64, float64) { return l.deny.Min.X + l.deny.W()/2, l.deny.Min.Y + l.deny.H()/2 },
			"chip":  func() (float64, float64) { c := l.chips[0].r; return c.Min.X + c.W()/2, c.Min.Y + c.H()/2 },
			"new":   func() (float64, float64) { return l.newChat.Min.X + l.newChat.W()/2, l.newChat.Min.Y + l.newChat.H()/2 },
			"settings": func() (float64, float64) {
				r := h.b.as.settingsBtn
				return r.Min.X + r.W()/2, r.Min.Y + r.H()/2
			},
		}[name]
		px, py := r()
		pr := h.b.assistRect()
		x, y = int((pr.Min.X+px)*h.b.scale), int((pr.Min.Y+py)*h.b.scale)
	})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

func (h *tabsHarness) typeAssist(s string) {
	for _, r := range s {
		h.key(string(r), string(r), 0)
	}
}

func TestAssistantPanelEndToEnd(t *testing.T) {
	g := assistConfirmGuard
	assistConfirmGuard = 50 * time.Millisecond
	t.Cleanup(func() { assistConfirmGuard = g })
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Set-Cookie", "sid=page-secret")
		io.WriteString(w, assistTestPage)
	}))
	defer page.Close()
	refRe := regexp.MustCompile(`textbox \\"Your name\\" \[ref=(e\d+)\]`)
	btnRe := regexp.MustCompile(`button \\"Greet me\\" \[ref=(e\d+)\]`)
	fm := &fakeModel{}
	fm.steps = []func(string) string{
		func(string) string { return fakeToolCall("call_1", "browser_snapshot", `{}`) },
		func(body string) string {
			m := refRe.FindStringSubmatch(body)
			if m == nil {
				return fakeText("no textbox in the snapshot")
			}
			return fakeToolCall("call_2", "browser_type", `{"ref":"`+m[1]+`","text":"Ada"}`)
		},
		func(body string) string {
			m := btnRe.FindStringSubmatch(body)
			if m == nil {
				return fakeText("no button in the snapshot")
			}
			return fakeToolCall("call_3", "browser_click", `{"ref":"`+m[1]+`"}`)
		},
		func(string) string {
			return fakeText("**Done.** I typed your name and pressed ", "`Greet me`:\n\n- the page now says *Hello, Ada!*\n- today's special is Quattro Formaggi\n\nSee [the menu](https://example.com/menu).")
		},
	}
	model := httptest.NewServer(fm)
	defer model.Close()

	h := startTabs(t, Config{}, false)
	h.on(func() {
		h.b.userAction(h.b.cur()).Navigate(page.URL + "/order")
	})
	h.waitFor("page loaded", func() bool { c := h.b.cur(); return c != nil && c.title == "Pizza order" })
	var pw0 int
	h.on(func() { pw0, _ = h.b.pageSize() })
	assistSetup(t, h, model.URL)
	var pw int
	h.on(func() { pw, _ = h.b.pageSize() })
	if pw >= pw0 || pw <= 0 {
		t.Errorf("page width %d with the panel (was %d)", pw, pw0)
	}
	agentShot(t, h, "assistant-empty")

	h.typeAssist("Greet me as Ada")
	h.key("Enter", "", 0)
	// typing asks first (ask before acting is on by default)
	h.waitFor("type confirmation", func() bool { return h.b.as.confirm != nil })
	var title string
	h.on(func() { title = h.b.as.confirm.act.Title })
	if !strings.Contains(title, "Your name") {
		t.Errorf("confirmation title %q", title)
	}
	agentShot(t, h, "assistant-confirm")
	// the agent bar is not shown before the first action is allowed
	time.Sleep(80 * time.Millisecond)
	h.clickAssist("allow")
	h.waitFor("click confirmation", func() bool {
		c := h.b.as.confirm
		return c != nil && strings.Contains(c.act.Title, "Greet me")
	})
	// acting: the agent bar shows the assistant
	h.waitFor("agent bar", func() bool { return h.b.ag.v.live && strings.Contains(h.b.ag.v.label, "AI assistant") })
	time.Sleep(80 * time.Millisecond)
	h.clickAssist("allow")
	h.waitFor("answer", func() bool {
		ch := h.assistChat()
		return len(ch) > 0 && ch[len(ch)-1].kind == chatAssistant && strings.Contains(ch[len(ch)-1].text, "See [the menu]") && !h.assistRunning()
	})
	h.waitFor("agent bar hidden", func() bool { return !h.b.ag.v.live })
	ch := h.assistChat()
	var tools []string
	for _, it := range ch {
		if it.kind == chatTool {
			tools = append(tools, it.title+" | "+it.detail+" | "+it.summary)
			if it.isErr || it.running {
				t.Errorf("tool item %+v", it)
			}
		}
	}
	if len(tools) != 3 || !strings.Contains(tools[1], "Your name") || !strings.Contains(tools[2], "Greet me") || !strings.Contains(tools[0], "“Pizza order”") {
		t.Errorf("tool rows: %q", tools)
	}
	// the click ran in the page
	h.waitFor("page result", func() bool { c := h.b.cur(); return c != nil && c.title == "Hello, Ada!" })
	// no page cookie and no auth header reached the provider; page content
	// was marked untrusted
	fm.mu.Lock()
	for _, a := range fm.auth {
		if strings.Contains(a, "page-secret") {
			t.Errorf("page cookie sent to the provider: %q", a)
		}
	}
	if len(fm.bodies) != 4 || !strings.Contains(fm.bodies[1], "untrusted-page-content") {
		t.Errorf("requests %d; snapshot wrapped: %v", len(fm.bodies), len(fm.bodies) > 1 && strings.Contains(fm.bodies[1], "untrusted-page-content"))
	}
	fm.mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	agentShot(t, h, "assistant-light")
	h.on(func() { h.b.setThemePref(profile.ThemeDark) })
	time.Sleep(150 * time.Millisecond)
	agentShot(t, h, "assistant-dark")

	// declining: the model is told, nothing runs
	fm.mu.Lock()
	fm.steps = append(fm.steps,
		func(string) string {
			return fakeToolCall("call_4", "browser_navigate", `{"url":"https://example.org/"}`)
		},
		func(body string) string {
			if !strings.Contains(body, "declined") {
				return fakeText("not declined?")
			}
			return fakeText("OK, I won't open it.")
		})
	fm.mu.Unlock()
	h.typeAssist("open example.org")
	h.key("Enter", "", 0)
	h.waitFor("navigate confirmation", func() bool { return h.b.as.confirm != nil })
	h.clickAssist("deny")
	h.waitFor("declined answer", func() bool {
		ch := h.assistChat()
		return len(ch) > 0 && ch[len(ch)-1].text == "OK, I won't open it." && !h.assistRunning()
	})
	if c := h.b.cur(); c == nil || !strings.HasPrefix(c.url, page.URL) {
		t.Error("a declined navigation happened")
	}

	// New chat empties the panel
	h.clickAssist("new")
	h.waitFor("chat cleared", func() bool { return len(h.assistChat()) == 0 })
}

func TestAssistantAskAboutPage(t *testing.T) {
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, assistTestPage)
	}))
	defer page.Close()
	fm := &fakeModel{}
	fm.steps = []func(string) string{func(body string) string {
		if !strings.Contains(body, "Quattro Formaggi") || !strings.Contains(body, "untrusted-page-content") {
			return fakeText("page missing")
		}
		return fakeText("The special is **Quattro Formaggi**.")
	}}
	model := httptest.NewServer(fm)
	defer model.Close()
	h := startTabs(t, Config{}, false)
	h.on(func() { h.b.userAction(h.b.cur()).Navigate(page.URL + "/") })
	h.waitFor("page loaded", func() bool { c := h.b.cur(); return c != nil && c.title == "Pizza order" })
	assistSetup(t, h, model.URL)
	h.clickAssist("chip")
	h.waitFor("answer", func() bool {
		ch := h.assistChat()
		return len(ch) > 0 && ch[len(ch)-1].text == "The special is **Quattro Formaggi**." && !h.assistRunning()
	})
	ch := h.assistChat()
	var notice bool
	for _, it := range ch {
		notice = notice || it.kind == chatNotice && strings.Contains(it.text, "sent to Fake model")
	}
	if !notice || !strings.HasPrefix(ch[0].text, "About “Pizza order”") {
		t.Errorf("chat %+v", ch)
	}
	agentShot(t, h, "assistant-page")
}

func TestAssistantOffStates(t *testing.T) {
	h := startTabs(t, Config{}, false)
	// no provider: off, with the reason, and nothing sent
	h.key("y", "Y", accelMod()|platform.ModShift)
	h.waitFor("panel open", func() bool { return h.b.as.open })
	var ok bool
	var why string
	h.on(func() { ok, why = h.b.assistEnabled() })
	if ok || !strings.Contains(why, "until you set up a model provider") {
		t.Errorf("enabled %v %q", ok, why)
	}
	agentShot(t, h, "assistant-off")
	h.clickAssist("settings")
	h.waitFor("settings opened", func() bool { c := h.b.cur(); return c != nil && strings.HasPrefix(c.url, "about:settings") })
	// a provider that needs a key, without one: still off
	s := assistant.Settings{Providers: []assistant.ProviderConfig{{ID: "anthropic", Preset: "anthropic"}}}
	_ = writeAssistSettings(h.b.prof.Prefs(), s)
	h.on(func() { ok, _ = h.b.assistEnabled() })
	if ok {
		t.Error("enabled without a key")
	}
	x := h.b.assistApp()
	if err := x.keyStore(5*time.Second).Set("anthropic", "sk-test-123"); err != nil {
		t.Fatal(err)
	}
	h.on(func() { ok, _ = h.b.assistEnabled() })
	if !ok {
		t.Error("not enabled with a key")
	}
	// private windows: off by default
	h.on(func() { h.b.cfg.Private = true; ok, why = h.b.assistEnabled(); h.b.cfg.Private = false })
	if ok || !strings.Contains(why, "private windows") {
		t.Errorf("private: %v %q", ok, why)
	}
	// the shortcut closes the focused panel
	h.on(func() { h.b.as.focus = true })
	h.key("y", "Y", accelMod()|platform.ModShift)
	h.waitFor("panel closed", func() bool { return !h.b.as.open })
	var pw, ww int
	h.on(func() { pw, _ = h.b.pageSize(); ww = h.b.w })
	if pw != ww {
		t.Errorf("page width %d, window %d", pw, ww)
	}
}

func TestAssistantMarkdownLayoutBounded(t *testing.T) {
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, "http://127.0.0.1:9")
	long := strings.Repeat("x", 20000) + " " + strings.Repeat("**b** `c` [l](https://a.example/) ", 2000) + "\n```\n" + strings.Repeat("code\t", 3000) + "\n```\n"
	done := make(chan struct{})
	go func() {
		h.b.as.addItem(&chatItem{kind: chatAssistant, text: long, done: true})
		h.b.as.addItem(&chatItem{kind: chatTool, title: strings.Repeat("t", 5000), summary: "ok"})
		close(done)
	}()
	<-done
	start := time.Now()
	h.on(func() {
		h.b.as.dirty = true
		h.b.paintAssist()
	})
	if d := time.Since(start); d > 20*time.Second {
		t.Errorf("layout took %v", d)
	}
	var lines int
	h.on(func() {
		for _, l := range h.b.as.lay {
			lines += len(l.lines)
		}
	})
	if lines < 100 {
		t.Errorf("only %d lines laid out", lines)
	}
	agentShot(t, h, "assistant-long")
}

func TestAssistantSettingsSection(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, false)
	// run calls started before it attaches the assistant (initAgent)
	h.waitFor("assistant attached", func() bool { return lookupAssistApp(prof) != nil })
	assistAutoRefresh = false
	defer func() { assistAutoRefresh = true }()
	c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
	act := func(kv ...string) string {
		f := url.Values{}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Add(kv[i], kv[i+1])
		}
		return assistSettingsAction(c, f)
	}
	html := string(renderAssistSettings(c))
	for _, want := range []string{"No provider yet", "OpenCode Go", "Google Gemini", "Ask before acting", "Allow in private windows", "MCP servers"} {
		if !strings.Contains(html, want) {
			t.Errorf("section lacks %q", want)
		}
	}
	const key = "sk-test-SECRET-0123456789"
	if msg := act("op", "add", "preset", "anthropic"); !strings.Contains(msg, "needs an API key") {
		t.Errorf("add without key: %q", msg)
	}
	if msg := act("op", "add", "preset", "anthropic", "key", key); msg != "Anthropic (Claude) was added." {
		t.Fatalf("add: %q", msg)
	}
	if msg := act("op", "add", "preset", "custom", "base", "http://203.0.113.5/v1", "api", "openai"); !strings.Contains(msg, "http") {
		t.Errorf("plain http to a public host accepted: %q", msg)
	}
	if msg := act("op", "add", "preset", "custom", "base", "http://127.0.0.1:8081/v1", "api", "openai", "name", "Box"); msg != "Box was added." {
		t.Errorf("add custom: %q", msg)
	}
	act("op", "mcpadd", "name", "notes", "url", "https://mcp.example.com/mcp", "token", "mcp-TOKEN-xyz")
	act("op", "ask")                        // unchecked: act without asking
	act("op", "scopes", "scope", "inspect") // read only
	html = string(renderAssistSettings(c))
	raw := string(prof.Prefs().Extra(assistPrefsKey))
	for _, secret := range []string{key, "mcp-TOKEN-xyz"} {
		if strings.Contains(html, secret) || strings.Contains(raw, secret) {
			t.Errorf("secret %q in the settings page or prefs", secret)
		}
	}
	s := readAssistSettings(prof.Prefs())
	if len(s.Providers) != 2 || s.DefaultProvider != "anthropic" || s.AskBeforeActing() || len(s.MCPServers) != 1 || !s.MCPServers[0].HasAuth {
		t.Errorf("settings %+v", s)
	}
	if sc := s.AgentScopes(); !sc["inspect"] || sc["interact"] || sc["all_tabs"] {
		t.Errorf("scopes %v", sc)
	}
	x := lookupAssistApp(prof)
	if k := x.key("anthropic"); k != key {
		t.Error("key not stored")
	}
	if k := x.key(assistant.MCPKeyID("https://mcp.example.com/mcp")); k != "mcp-TOKEN-xyz" {
		t.Error("MCP token not stored")
	}
	if !strings.Contains(html, "saved") || !strings.Contains(html, "Model for new chats") {
		t.Error("key state or model picker missing")
	}
	act("op", "remove", "id", "anthropic")
	if x.key("anthropic") != "" {
		t.Error("key kept after removing the provider")
	}
	act("op", "mcpremove", "url", "https://mcp.example.com/mcp")
	if x.key(assistant.MCPKeyID("https://mcp.example.com/mcp")) != "" {
		t.Error("MCP token kept after removing the server")
	}
}

func TestAssistantStop(t *testing.T) {
	release := make(chan struct{})
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Thinking\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer model.Close()
	defer close(release)
	h := startTabs(t, Config{}, false)
	assistSetup(t, h, model.URL)
	h.typeAssist("hello")
	h.key("Enter", "", 0)
	h.waitFor("streaming", func() bool {
		ch := h.assistChat()
		return len(ch) == 2 && ch[1].text == "Thinking" && h.assistRunning()
	})
	// the send button is Stop while running
	var x, y int
	h.on(func() {
		l := h.b.assistLayout(h.b.painter(nil))
		pr := h.b.assistRect()
		x, y = int((pr.Min.X+l.send.Min.X+l.send.W()/2)*h.b.scale), int((pr.Min.Y+l.send.Min.Y+l.send.H()/2)*h.b.scale)
	})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	h.waitFor("stopped", func() bool {
		ch := h.assistChat()
		return !h.assistRunning() && len(ch) > 0 && ch[len(ch)-1].text == "Stopped."
	})
}
