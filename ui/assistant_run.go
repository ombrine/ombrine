package ui

import (
	"context"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"

	"browser/assistant"
)

// A run of the assistant's agent loop for one user message: on its own
// goroutine; it writes the chat under assistWin.mu and wakes the UI.

const assistPageChars = 60000 // page text sent by "Ask about this page"

// assistPageAllowed reports whether a page's content may be sent to the
// model: web pages only (never internal pages, local files or data).
func assistPageAllowed(u string) bool {
	p, err := url.Parse(u)
	return err == nil && (p.Scheme == "http" || p.Scheme == "https") && p.Host != ""
}

// assistSubmit sends the input (page: with the current tab's content).
func (b *Browser) assistSubmit(page bool) {
	if ok, _ := b.assistEnabled(); !ok {
		return
	}
	b.as.mu.Lock()
	running := b.as.running
	b.as.mu.Unlock()
	if running {
		return
	}
	q := strings.TrimSpace(b.as.field.text())
	if q == "" && !page {
		return
	}
	c, have := b.currentChoice()
	if !have {
		return
	}
	x := b.assistApp()
	s := x.settings()
	pc, ok := s.Provider(c.provider)
	if !ok {
		return
	}
	shown := q
	if page {
		t := b.cur()
		if t == nil || !assistPageAllowed(t.url) {
			b.as.addItem(&chatItem{kind: chatError, text: "This page can't be shared with the assistant: only web pages can (never browser pages, local files or passwords)."})
			b.as.dirty = true
			return
		}
		if shown == "" {
			shown = "Summarize this page."
		}
		title := t.title
		if title == "" {
			title = displayURL(t.url)
		}
		shown = "About “" + cleanAgentText(title, 80) + "”: " + shown
	}
	b.as.field.clear()
	b.as.stick = true
	b.startAssistRun(x, s, pc, c.model, q, shown, page)
}

// assistStop cancels the running message.
func (b *Browser) assistStop() {
	b.as.mu.Lock()
	cancel := b.as.cancel
	b.as.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if c := b.as.confirm; c != nil {
		b.answerConfirmNow(false)
	}
}

// closeAssist stops the window's run (the window is closing).
func (b *Browser) closeAssist() { b.assistStop() }

func (b *Browser) startAssistRun(x *assistApp, s assistant.Settings, pc assistant.ProviderConfig, model, q, shown string, page bool) {
	ctx, cancel := context.WithCancel(context.Background())
	as := &b.as
	as.mu.Lock()
	as.running = true
	as.cancel = cancel
	as.runID++
	runID := as.runID
	if as.conv == nil {
		as.conv = &assistant.Conversation{}
	}
	if as.session == "" {
		as.session = assistant.NewSessionID()
	}
	conv, session := as.conv, as.session
	as.addLocked(&chatItem{kind: chatUser, text: shown})
	as.mu.Unlock()
	as.dirty = true

	host := newAssistHost(b)
	aa := b.ag.aa
	name := pc.DisplayName()
	label := "AI assistant: " + name + " · " + model
	go func() {
		err := b.assistRun(ctx, runParams{x: x, s: s, pc: pc, model: model, q: q, page: page, conv: conv, session: session, host: host, label: label, cancel: cancel, aa: aa})
		as.mu.Lock()
		if as.runID == runID {
			as.running = false
			as.cancel = nil
		}
		for i := len(as.chat) - 1; i >= 0; i-- {
			if it := as.chat[i]; it.kind == chatTool && it.running {
				it.running, it.isErr, it.summary = false, true, "stopped"
				as.ver++
				it.ver = as.ver
			}
		}
		switch {
		case err == nil:
		case errors.Is(err, context.Canceled):
			as.addLocked(&chatItem{kind: chatNotice, text: "Stopped."})
		case errors.Is(err, assistant.ErrMaxIterations):
			as.addLocked(&chatItem{kind: chatNotice, text: "Stopped after the step limit for one message. Send a message to continue."})
		default:
			as.addLocked(&chatItem{kind: chatError, text: assistErrText(err)})
		}
		as.mu.Unlock()
		cancel()
		b.postUser(func() {
			if c := b.as.confirm; c != nil {
				b.answerConfirmNow(false)
			}
			b.as.dirty = true
		})
	}()
}

type runParams struct {
	x       *assistApp
	s       assistant.Settings
	pc      assistant.ProviderConfig
	model   string
	q       string
	page    bool
	conv    *assistant.Conversation
	session string
	host    *assistHost
	label   string
	cancel  func()
	aa      *agentApp
}

func (b *Browser) assistRun(ctx context.Context, rp runParams) error {
	as := &b.as
	key := rp.x.key(rp.pc.ID)
	prov, err := assistant.NewProviderSession(rp.pc, key, rp.model, rp.session)
	if err != nil {
		return err
	}
	ts := assistant.NewToolSet()
	var br *assistant.Browser
	if rp.host != nil {
		opts := assistant.BrowserOptions{Host: rp.host, Scopes: rp.s.AgentScopes(), UploadDir: rp.s.UploadDir, Label: rp.label, Vision: !rp.pc.NoVision}
		if rp.aa != nil {
			opts.OnAudit = rp.aa.onAudit
		}
		br, err = assistant.OpenBrowser(opts)
		if err != nil {
			return err
		}
		defer br.Close()
		if err := br.AddTools(ctx, ts); err != nil {
			as.addItem(&chatItem{kind: chatNotice, text: "The browser tools are not available: " + oneLine(err.Error(), 200)})
		}
		// Stop in the agent bar closes the session: end the run
		go func() {
			select {
			case <-br.Session.Done():
				rp.cancel()
			case <-ctx.Done():
			}
		}()
	}
	browserTools := ts.Len() > 0
	var servers []string
	for _, srv := range rp.s.MCPServers {
		if srv.Off {
			continue
		}
		tok := ""
		if srv.HasAuth {
			tok = rp.x.key(assistant.MCPKeyID(srv.URL))
		}
		conn, tools, err := assistant.ConnectMCP(ctx, srv, tok)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			as.addItem(&chatItem{kind: chatNotice, text: "MCP server " + cleanAgentText(srv.Name, 40) + " is not available: " + oneLine(err.Error(), 200)})
			continue
		}
		defer conn.Close()
		conn.AddTools(ts, tools)
		servers = append(servers, srv.Name)
	}
	q := rp.q
	msg := assistant.TextMessage(assistant.RoleUser, q)
	if rp.page {
		if br == nil {
			return errors.New("the page can't be read")
		}
		text, err := br.PageContext(ctx, assistPageChars)
		if err != nil {
			return errors.New("the page can't be read: " + oneLine(err.Error(), 200))
		}
		msg = assistant.PageQuestion(text, q)
		host := providerHost(rp.s, rp.pc.ID)
		as.addItem(&chatItem{kind: chatNotice, text: "This page's content was sent to " + rp.pc.DisplayName() + " (" + host + ")."})
	}
	var acting bool
	cfg := &assistant.Config{
		Provider: prov,
		Model:    rp.model,
		System: assistant.SystemPrompt(assistant.SystemPromptOptions{
			Now: time.Now(), BrowserTools: browserTools, AskBeforeActing: rp.s.AskBeforeActing(), MCPServers: servers,
		}),
		Tools:           ts,
		MaxIterations:   rp.s.MaxSteps,
		AskBeforeActing: rp.s.AskBeforeActing(),
		Confirm:         b.assistConfirm,
		OnActing: func() {
			if br != nil && rp.aa != nil && !acting {
				acting = true
				rp.aa.addSession(br.Session, cleanAgentText(rp.label, 60), "assistant")
			}
		},
		OnEvent: func(e assistant.LoopEvent) { b.assistEvent(rp.host, e) },
	}
	return assistant.Run(ctx, cfg, rp.conv, msg)
}

// assistEvent applies a loop event to the chat (run goroutine).
func (b *Browser) assistEvent(host *assistHost, e assistant.LoopEvent) {
	as := &b.as
	var tabLabel string
	if e.Kind == assistant.LoopToolRun && host != nil && strings.HasPrefix(e.Action.Tool, "browser_") {
		tabLabel = host.tabLabel(e.Action.Detail)
	}
	as.mu.Lock()
	switch e.Kind {
	case assistant.LoopText:
		var last *chatItem
		if n := len(as.chat); n > 0 && as.chat[n-1].kind == chatAssistant && !as.chat[n-1].done {
			last = as.chat[n-1]
		}
		if last == nil {
			last = &chatItem{kind: chatAssistant}
			as.addLocked(last)
		}
		if len(last.text) < 1<<20 {
			last.text += e.Text
		}
		as.ver++
		last.ver = as.ver
	case assistant.LoopTurn:
		if n := len(as.chat); n > 0 && as.chat[n-1].kind == chatAssistant {
			as.chat[n-1].done = true
		}
	case assistant.LoopToolRun:
		detail := e.Action.Detail
		if tabLabel != "" {
			detail = "on " + tabLabel
		}
		as.addLocked(&chatItem{kind: chatTool, title: cleanAgentText(e.Action.Title, 200), detail: cleanAgentText(detail, 120), callID: e.CallID, running: true})
	case assistant.LoopToolDone:
		var it *chatItem
		for i := len(as.chat) - 1; i >= 0 && i >= len(as.chat)-64; i-- {
			if as.chat[i].kind == chatTool && as.chat[i].callID == e.CallID {
				it = as.chat[i]
				break
			}
		}
		if it == nil {
			it = &chatItem{kind: chatTool, title: cleanAgentText(e.Action.Title, 200), callID: e.CallID}
			as.addLocked(it)
		}
		it.running = false
		it.isErr = e.IsError
		it.summary = strings.TrimSuffix(cleanAgentText(e.Summary, 160), ":")
		as.ver++
		it.ver = as.ver
	case assistant.LoopRetry:
		as.addLocked(&chatItem{kind: chatNotice, text: "The provider is busy; retrying in " + strconv.Itoa(int(e.Wait.Round(time.Second)/time.Second)) + " s."})
	case assistant.LoopNotice:
		as.addLocked(&chatItem{kind: chatNotice, text: cleanAgentText(e.Text, 300)})
	case assistant.LoopUsage:
		as.usage = e.Usage
	}
	as.mu.Unlock()
	b.post(func() { b.as.dirty = true })
}

// tabLabel names the tab a browser tool acts on: detail ends with
// "tab <id>" (assistant/browser.go describe), else the active tab.
func (h *assistHost) tabLabel(detail string) string {
	id := ""
	if strings.HasPrefix(detail, "tab ") {
		id = detail[4:]
	} else if i := strings.LastIndex(detail, "; tab "); i >= 0 {
		id = detail[i+6:]
	}
	for _, t := range h.Tabs() {
		if (id == "" && t.Active) || (id != "" && t.ID == id) {
			s := t.Title
			if s == "" {
				s = displayURL(t.URL)
			}
			return "“" + cleanAgentText(s, 60) + "”"
		}
	}
	return ""
}

// assistConfirm asks the user to allow an action (run goroutine; blocks
// until answered or ctx ends).
func (b *Browser) assistConfirm(ctx context.Context, a assistant.Action) bool {
	a.Title, a.Detail, a.Reason = cleanAgentText(a.Title, 300), cleanAgentText(a.Detail, 200), cleanAgentText(a.Reason, 40)
	c := &assistConfirm{act: a, ch: make(chan bool, 1)}
	b.postUser(func() {
		if old := b.as.confirm; old != nil {
			b.answerConfirmNow(false)
		}
		c.shown = time.Now()
		b.as.confirm = c
		if !b.as.open {
			b.setAssistOpen(true)
		}
		b.as.dirty = true
	})
	select {
	case v := <-c.ch:
		return v
	case <-ctx.Done():
		b.postUser(func() {
			if b.as.confirm == c {
				b.as.confirm = nil
				b.as.dirty = true
			}
		})
		return false
	}
}

// answerConfirm answers the shown confirmation; Allow is ignored right
// after it appears (a click meant for something else).
func (b *Browser) answerConfirm(allow bool) {
	c := b.as.confirm
	if c == nil {
		return
	}
	if allow && time.Since(c.shown) < assistConfirmGuard {
		return
	}
	b.answerConfirmNow(allow)
}

func (b *Browser) answerConfirmNow(allow bool) {
	c := b.as.confirm
	if c == nil {
		return
	}
	b.as.confirm = nil
	if !c.done {
		c.done = true
		select {
		case c.ch <- allow:
		default:
		}
	}
	b.as.dirty = true
}

// assistErrText is the chat text of a failed message (keys never appear:
// the adapters redact them).
func assistErrText(err error) string {
	var ae *assistant.APIError
	if errors.As(err, &ae) {
		switch ae.Status {
		case 401, 403:
			return "The provider refused the API key (HTTP " + strconv.Itoa(ae.Status) + "): check it in Settings, section AI assistant. " + oneLine(ae.Message, 200)
		case 404:
			return "The provider does not know this model or address (HTTP 404). " + oneLine(ae.Message, 200)
		case 429:
			return "The provider's rate limit or quota is reached (HTTP 429). " + oneLine(ae.Message, 200)
		}
	}
	if errors.Is(err, assistant.ErrNoKey) {
		return "No API key is set for this provider: add one in Settings, section AI assistant."
	}
	return "Error: " + oneLine(err.Error(), 400)
}

// oneLine flattens s to one line of at most n runes.
func oneLine(s string, n int) string {
	return cleanAgentText(strings.Join(strings.Fields(s), " "), n)
}
