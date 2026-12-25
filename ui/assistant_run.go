package ui

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"browser/agent"
	"browser/assistant"
	"browser/internal/i18n"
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

// assistReqKind is what a message sends besides the user's text.
type assistReqKind int

const (
	reqPlain     assistReqKind = iota
	reqPage                    // the current tab's text (Summarize page / Ask about page)
	reqTranslate               // the current tab's text, to translate
	reqSelection               // the text selected on the page
	reqResume                  // Retry: ask again for the answer to the last message
)

// assistReq is one message to send.
type assistReq struct {
	kind      assistReqKind
	q         string // the user's text (may be empty for page actions)
	shown     string // the chat row
	selection string // reqSelection
	origin    string // reqSelection: the page's origin
	lang      string // reqTranslate: language name
}

// assistSubmit sends the input (page: with the current tab's content).
func (b *Browser) assistSubmit(page bool) {
	q := strings.TrimSpace(b.as.field.text())
	if q == "" && !page {
		return
	}
	req := assistReq{kind: reqPlain, q: q, shown: q}
	if page {
		req.kind = reqPage
	}
	b.assistSend(req)
}

// assistSend starts a message (UI goroutine).
func (b *Browser) assistSend(req assistReq) {
	if ok, _ := b.assistEnabled(); !ok {
		return
	}
	b.as.mu.Lock()
	running := b.as.running
	b.as.mu.Unlock()
	if running {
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
	if req.kind == reqPage || req.kind == reqTranslate || req.kind == reqSelection {
		t := b.cur()
		if t == nil || !assistPageAllowed(t.url) {
			b.as.addItem(&chatItem{kind: chatError, text: i18n.T("assistant_run.page_not_shareable", "This page can't be shared with the assistant: only web pages can (never browser pages, local files or passwords).")})
			b.as.dirty = true
			return
		}
		title := t.title
		if title == "" {
			title = displayURL(t.url)
		}
		title = cleanAgentText(title, 80)
		switch req.kind {
		case reqPage:
			if req.shown == "" {
				req.shown = i18n.T("assistant_run.summarize", "Summarize this page.")
			}
			req.shown = i18n.T("assistant_run.about_page", "About “{title}”: {text}", "title", title, "text", req.shown)
		case reqTranslate:
			req.shown = i18n.T("assistant_run.about_page", "About “{title}”: {text}", "title", title,
				"text", i18n.T("assistant_run.translate_into", "Translate this page into {lang}.", "lang", langNameOfEnglish(req.lang)))
		case reqSelection:
			sel := strings.Join(strings.Fields(req.selection), " ")
			q := req.q
			if q == "" {
				q = i18n.T("assistant_run.explain", "Explain this.")
			}
			req.shown = i18n.T("assistant_run.about_selection", "About the selection “{sel}”: {text}", "sel", cleanAgentText(sel, 120), "text", q)
		}
	}
	b.as.history = false
	if req.kind != reqResume {
		b.as.field.clear()
	}
	b.as.stick = true
	b.startAssistRun(x, s, pc, c, req)
}

// assistRetry retries the last message after an error.
func (b *Browser) assistRetry() {
	b.as.mu.Lock()
	can := false
	if n := len(b.as.chat); n > 0 && b.as.chat[n-1].kind == chatError && b.as.chat[n-1].retry && !b.as.running {
		b.as.chat[n-1].retry = false
		b.as.ver++
		b.as.chat[n-1].ver = b.as.ver
		can = true
	}
	b.as.mu.Unlock()
	if can {
		b.assistSend(assistReq{kind: reqResume})
	}
}

// assistStop cancels the active chat's running message.
func (b *Browser) assistStop() { b.stopAssistWin(b.as) }

// stopAssistWin cancels the running message and pending confirmation of as.
func (b *Browser) stopAssistWin(as *assistWin) {
	if as == nil {
		return
	}
	as.mu.Lock()
	cancel := as.cancel
	as.mu.Unlock()
	if cancel != nil {
		cancel()
		b.assistStopLoadsIn(as) // assistant_mode.go: the pages it was opening
	}
	if c := as.confirm; c != nil {
		b.answerConfirmIn(as, false)
	}
}

// closeAssist stops every assistant run of the window (the window is closing).
func (b *Browser) closeAssist() {
	b.stopAssistWin(&b.asReg)
	b.stopAssistWin(b.privTabs.as)
}

func (b *Browser) startAssistRun(x *assistApp, s assistant.Settings, pc assistant.ProviderConfig, c modelChoice, req assistReq) {
	model := c.model
	ctx, cancel := context.WithCancel(context.Background())
	as := b.as
	privTurn := b.curPrivate()
	as.mu.Lock()
	as.running = true
	as.cancel = cancel
	as.runID++
	runID := as.runID
	if privTurn {
		as.touchedPrivate = true
	}
	if as.conv == nil {
		as.conv = &assistant.Conversation{}
	}
	if as.session == "" {
		as.session = assistant.NewSessionID()
	}
	if as.created.IsZero() {
		as.created = time.Now()
	}
	as.label = c.label
	conv, session := as.conv, as.session
	if req.kind != reqResume {
		// a message that failed is replaced, not repeated
		if conv.DropUnanswered() > 0 {
			for _, it := range as.chat {
				if it.retry {
					it.retry = false
					as.ver++
					it.ver = as.ver
				}
			}
		}
		as.addLocked(&chatItem{kind: chatUser, text: req.shown})
	}
	as.mu.Unlock()
	b.syncAssistMode()
	yolo := b.assistYolo()
	ask := b.assistModeNow() == "ask"
	as.md.navTabs = nil
	as.dirty = true

	host := newAssistHost(b)
	aa := b.ag.aa
	if privTurn || (host != nil && host.private) {
		// Private runs never record URLs or sessions on the regular agentApp.
		aa = nil
	}
	name := pc.DisplayName()
	label := i18n.T("assistant_run.session_label", "AI assistant: {name} · {model}", "name", name, "model", model)
	if b.assistYolo() {
		label = i18n.T("assistant_run.session_label_yolo", "AI assistant (YOLO): {name} · {model}", "name", name, "model", model)
	}
	save := !privTurn && b.assistSaveAllowed(s)
	go func() {
		err := b.assistRun(ctx, runParams{as: as, x: x, s: s, pc: pc, model: model, req: req, conv: conv, session: session, host: host, label: label, cancel: cancel, aa: aa, yolo: yolo, ask: ask})
		as.mu.Lock()
		if as.runID == runID {
			as.running = false
			as.cancel = nil
		}
		for i := len(as.chat) - 1; i >= 0; i-- {
			if it := as.chat[i]; it.kind == chatTool && it.running {
				it.running, it.isErr, it.summary = false, true, i18n.T("assistant_run.tool_stopped", "stopped")
				as.ver++
				it.ver = as.ver
			}
		}
		switch {
		case err == nil:
		case errors.Is(err, context.Canceled):
			as.addLocked(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.stopped", "Stopped.")})
		case errors.Is(err, assistant.ErrMaxSteps):
			// the loop's notice says it
		case errors.Is(err, assistant.ErrMaxIterations):
			as.addLocked(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.step_limit", "Stopped after the step limit for one message. Send a message to continue.")})
		default:
			// Retry asks again for the answer (the conversation ends
			// with the message or tool results awaiting it)
			n := len(conv.Messages)
			canRetry := n > 0 && conv.Messages[n-1].Role == assistant.RoleUser && !errors.Is(err, assistant.ErrNoKey)
			as.addLocked(&chatItem{kind: chatError, text: assistErrText(err, pc.DisplayName(), providerHost(s, pc.ID)), retry: canRetry})
		}
		as.mu.Unlock()
		cancel()
		if save {
			b.assistSaveChat(x, as)
		}
		b.postUser(func() {
			if c := as.confirm; c != nil {
				b.answerConfirmIn(as, false)
			}
			as.dirty = true
		})
	}()
}

type runParams struct {
	as      *assistWin
	x       *assistApp
	s       assistant.Settings
	pc      assistant.ProviderConfig
	model   string
	req     assistReq
	conv    *assistant.Conversation
	session string
	host    *assistHost
	label   string
	cancel  func()
	aa      *agentApp
	yolo    bool // YOLO when the message started (the step limit)
	ask     bool // "ask before acting" when it started (the system prompt)
}

func (b *Browser) assistRun(ctx context.Context, rp runParams) error {
	as := rp.as
	key := rp.x.key(rp.pc.ID)
	prov, err := assistant.NewProviderSession(rp.x.withHeaders(rp.pc), key, rp.model, rp.session)
	if err != nil {
		return err
	}
	ts := assistant.NewToolSet()
	var br *assistant.Browser
	if rp.host != nil {
		opts := assistant.BrowserOptions{Host: rp.host, Scopes: rp.s.AgentScopes(), UploadDir: rp.s.UploadDir, Label: rp.label, Vision: !rp.pc.NoVision}
		if rp.aa != nil {
			opts.OnAudit = rp.aa.onAudit
			opts.OnHelperAudit = rp.aa.onHelperAudit
		}
		br, err = assistant.OpenBrowser(opts)
		if err != nil {
			return err
		}
		defer br.Close()
		if err := br.AddTools(ctx, ts); err != nil {
			as.addItem(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.tools_unavailable", "The browser tools are not available: {err}", "err", oneLine(err.Error(), 200))})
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
			as.addItem(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.mcp_unavailable", "MCP server {name} is not available: {err}", "name", cleanAgentText(srv.Name, 40), "err", oneLine(err.Error(), 200))})
			continue
		}
		defer conn.Close()
		conn.AddTools(ts, tools)
		servers = append(servers, srv.Name)
	}
	req := rp.req
	msg := assistant.TextMessage(assistant.RoleUser, req.q)
	sent := func(what string) {
		host := providerHost(rp.s, rp.pc.ID)
		as.addItem(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.sent_to", "{what} was sent to {name} ({host}).", "what", what, "name", rp.pc.DisplayName(), "host", host)})
	}
	switch req.kind {
	case reqPage, reqTranslate:
		if br == nil {
			return errors.New(i18n.T("assistant_run.page_unreadable", "the page can't be read"))
		}
		text, err := br.PageContext(ctx, assistPageChars)
		if err != nil {
			return errors.New(i18n.T("assistant_run.page_unreadable_err", "the page can't be read: {err}", "err", oneLine(err.Error(), 200)))
		}
		q := req.q
		if req.kind == reqTranslate {
			q = assistant.TranslateRequest(req.lang)
		}
		// the same page content is sent once per chat
		sum := sha256.Sum256([]byte(stripUntrustedIDs(text)))
		key := hex.EncodeToString(sum[:])
		as.mu.Lock()
		again := as.pageSent[key]
		if !again {
			if as.pageSent == nil {
				as.pageSent = map[string]bool{}
			}
			if len(as.pageSent) < 256 {
				as.pageSent[key] = true
			}
		}
		as.mu.Unlock()
		if again {
			msg = assistant.TextMessage(assistant.RoleUser, "(The page content is unchanged since I sent it above.)\n\n"+q) // i18n:ignore (to the model)
			as.addItem(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.page_unchanged", "The page has not changed: its content was not sent again.")})
		} else {
			msg = assistant.PageQuestion(text, q)
			if utf8.RuneCountInString(text) >= assistPageChars {
				sent(i18n.T("assistant_run.page_content_cut", "This page's content (only its first {n} characters: the page is longer)", "n", assistPageChars))
			} else {
				sent(i18n.T("assistant_run.page_content", "This page's content"))
			}
		}
	case reqSelection:
		msg = assistant.SelectionQuestion(req.origin, req.selection, req.q)
		sent(i18n.T("assistant_run.selection", "The selected text"))
	}
	var acting bool
	cfg := &assistant.Config{
		Provider: prov,
		Model:    rp.model,
		System: assistant.SystemPrompt(assistant.SystemPromptOptions{
			Now: time.Now(), BrowserTools: browserTools, AskBeforeActing: rp.ask, MCPServers: servers,
		}),
		Tools:           ts,
		MaxIterations:   rp.s.MaxSteps,
		AskBeforeActing: rp.ask,
		Yolo:            rp.yolo,
		Mode:            as.liveMode, // assistant_mode.go
		Confirm:         func(ctx context.Context, a assistant.Action) bool { return b.assistConfirm(ctx, as, a) },
		OnActing: func() {
			if br != nil && rp.aa != nil && !acting {
				acting = true
				rp.aa.addSession(br.Session, cleanAgentText(rp.label, 60), "assistant")
			}
		},
		OnEvent: func(e assistant.LoopEvent) { b.assistEventIn(as, rp.host, e) },
	}
	if rp.yolo {
		cfg.MaxSteps = assistYoloSteps
	}
	if req.kind == reqResume {
		return assistant.Resume(ctx, cfg, rp.conv)
	}
	return assistant.Run(ctx, cfg, rp.conv, msg)
}

// assistEvent applies a loop event to the active chat.
func (b *Browser) assistEvent(host *assistHost, e assistant.LoopEvent) {
	b.assistEventIn(b.as, host, e)
}

// assistEventIn applies a loop event to as (run goroutine).
func (b *Browser) assistEventIn(as *assistWin, host *assistHost, e assistant.LoopEvent) {
	var tabLabel string
	if e.Kind == assistant.LoopToolRun && host != nil && strings.HasPrefix(e.Action.Tool, "browser_") {
		tabLabel = host.tabLabel(e.Action.Detail)
		b.assistNoteNav(as, host, e) // assistant_mode.go: Stop stops its loads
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
			// appended in a builder: re-concatenating the whole answer
			// for every delta is quadratic
			if as.streamItem != last {
				as.streamItem = last
				as.streamBuf = strings.Builder{}
				as.streamBuf.WriteString(last.text)
			}
			as.streamBuf.WriteString(e.Text)
			last.text = as.streamBuf.String()
		}
		as.ver++
		last.ver = as.ver
	case assistant.LoopTurn:
		if n := len(as.chat); n > 0 && as.chat[n-1].kind == chatAssistant {
			as.chat[n-1].done = true
		}
	case assistant.LoopToolRun:
		detail := assistText(e.Action.DetailText, e.Action.Detail) // assistant_text.go
		if tabLabel != "" {
			detail = i18n.T("assistant_run.on_tab", "on {tab}", "tab", tabLabel)
		}
		as.addLocked(&chatItem{kind: chatTool, title: cleanAgentText(assistText(e.Action.TitleText, e.Action.Title), 200), detail: cleanAgentText(detail, 120), callID: e.CallID, running: true})
	case assistant.LoopToolDone:
		var it *chatItem
		for i := len(as.chat) - 1; i >= 0 && i >= len(as.chat)-64; i-- {
			if as.chat[i].kind == chatTool && as.chat[i].callID == e.CallID {
				it = as.chat[i]
				break
			}
		}
		if it == nil {
			it = &chatItem{kind: chatTool, title: cleanAgentText(assistText(e.Action.TitleText, e.Action.Title), 200), callID: e.CallID}
			as.addLocked(it)
		}
		it.running = false
		it.isErr = e.IsError
		it.summary = strings.TrimSuffix(cleanAgentText(assistSummary(e.Summary), 160), ":")
		as.ver++
		it.ver = as.ver
	case assistant.LoopRetry:
		secs := strconv.Itoa(max(1, int(e.Wait.Round(time.Second)/time.Second)))
		if e.Network {
			as.addLocked(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.retry_network", "Can't reach the provider ({err}); retrying in {n} s.", "err", oneLine(strings.TrimPrefix(e.Text, "network error: "), 120), "n", secs)})
		} else {
			as.addLocked(&chatItem{kind: chatNotice, text: i18n.T("assistant_run.retry_busy", "The provider is busy; retrying in {n} s.", "n", secs)})
		}
	case assistant.LoopNotice:
		as.addLocked(&chatItem{kind: chatNotice, text: cleanAgentText(e.Text, 300)})
	case assistant.LoopUsage:
		as.usage = e.Usage
	}
	as.mu.Unlock()
	b.post(func() { as.dirty = true })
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
func (b *Browser) assistConfirm(ctx context.Context, as *assistWin, a assistant.Action) bool {
	assistTranslateAction(&a) // assistant_text.go: shown in the UI language
	a.Title, a.Detail, a.Reason = cleanAgentText(a.Title, 300), cleanAgentText(a.Detail, 200), cleanAgentText(a.Reason, 40)
	// page-influenced text (field names, link targets): no control or
	// bidi characters; the address is kept whole (shown wrapped)
	a.Lead, a.Warning = cleanAgentText(a.Lead, 300), cleanAgentText(a.Warning, 400)
	a.URL = cleanURLText(a.URL)
	if len(a.Lines) > 60 {
		a.Lines = a.Lines[:60]
	}
	for i, l := range a.Lines {
		a.Lines[i] = cleanAgentText(l, 400)
	}
	c := &assistConfirm{act: a, ch: make(chan bool, 1)}
	b.postUser(func() {
		if old := as.confirm; old != nil {
			b.answerConfirmIn(as, false)
		}
		c.shown = time.Now()
		as.confirm = c
		// Only auto-open/focus the panel if as is the active mode's panel
		// so a background private run never surfaces over a regular tab.
		if b.as == as {
			if !as.open {
				b.setAssistOpen(true)
			}
			// the keyboard goes to Deny (Tab reaches Allow; Enter on Allow
			// within assistConfirmGuard is ignored like a click), unless the
			// user is typing in the address bar
			if !b.addrFocus {
				b.acc.kfocus = ""
				as.focus, as.kf, as.kfRing = true, "deny", true
				as.picker = false
			}
		}
		as.dirty = true
	})
	select {
	case v := <-c.ch:
		return v
	case <-ctx.Done():
		b.postUser(func() {
			if as.confirm == c {
				as.confirm = nil
				as.dirty = true
			}
		})
		return false
	}
}

// answerConfirm answers the shown confirmation; Allow is ignored right
// after it appears (a click meant for something else).
func (b *Browser) answerConfirm(allow bool) {
	if b.as == nil {
		return
	}
	c := b.as.confirm
	if c == nil {
		return
	}
	if allow && time.Since(c.shown) < assistConfirmGuard {
		return
	}
	b.answerConfirmIn(b.as, allow)
}

func (b *Browser) answerConfirmNow(allow bool) {
	b.answerConfirmIn(b.as, allow)
}

func (b *Browser) answerConfirmIn(as *assistWin, allow bool) {
	if as == nil {
		return
	}
	c := as.confirm
	if c == nil {
		return
	}
	as.confirm = nil
	if as.kf == "allow" || as.kf == "deny" {
		as.kf, as.kfRing = "", false // back to the input
	}
	if !c.done {
		c.done = true
		select {
		case c.ch <- allow:
		default:
		}
	}
	as.dirty = true
}

// assistErrText is the chat text of a failed message (keys never appear:
// the adapters redact them). name and host identify the provider.
func assistErrText(err error, name, host string) string {
	if assistant.IsNetworkError(err) {
		where := name
		if host != "" {
			where += " (" + host + ")"
		}
		var ne *assistant.NetworkError
		errors.As(err, &ne)
		hint := i18n.T("assistant_run.hint_connection", "Check your connection")
		if ne != nil && ne.NotFound {
			hint = i18n.T("assistant_run.hint_not_found", "The server's name was not found: check the address in Settings")
		} else if strings.HasPrefix(host, "localhost") || strings.HasPrefix(host, "127.") || strings.HasPrefix(host, "[::1]") {
			hint = i18n.T("assistant_run.hint_local", "Check that the server is running on this computer")
		}
		return i18n.T("assistant_run.cant_reach", "Can't reach {where}: {err}. {hint}, then press Retry.", "where", where, "err", oneLine(strings.TrimPrefix(err.Error(), "network error: "), 160), "hint", hint)
	}
	var ae *assistant.APIError
	if errors.As(err, &ae) {
		switch ae.Status {
		case 401, 403:
			return i18n.T("assistant_run.key_refused", "The provider refused the API key (HTTP {status}): check it in Settings, section AI assistant.", "status", strconv.Itoa(ae.Status)) + " " + oneLine(ae.Message, 200)
		case 404:
			return i18n.T("assistant_run.not_found", "The provider does not know this model or address (HTTP 404).") + " " + oneLine(ae.Message, 200)
		case 429:
			return i18n.T("assistant_run.rate_limit", "The provider's rate limit or quota is reached (HTTP 429).") + " " + oneLine(ae.Message, 200)
		}
	}
	if errors.Is(err, assistant.ErrNoKey) {
		return i18n.T("assistant_run.no_key", "No API key is set for this provider: add one in Settings, section AI assistant.")
	}
	return i18n.T("assistant_run.error", "Error: {err}", "err", oneLine(err.Error(), 400))
}

// oneLine flattens s to one line of at most n runes.
func oneLine(s string, n int) string {
	return cleanAgentText(strings.Join(strings.Fields(s), " "), n)
}

// onHelperAudit records an audit entry of the assistant's own helper
// calls (naming a click target, reading the page) without counting it as
// an action in the agent bar.
func (aa *agentApp) onHelperAudit(e agent.AuditEntry) {
	aa.mu.Lock()
	if len(aa.audits) >= agentAuditKeep {
		aa.audits = append(aa.audits[:0], aa.audits[len(aa.audits)-agentAuditKeep/2:]...)
	}
	aa.audits = append(aa.audits, e)
	aa.mu.Unlock()
}

// stripUntrustedIDs removes the random block ids from page content (the
// same page reads with new ids each time).
func stripUntrustedIDs(s string) string {
	return untrustedIDRe.ReplaceAllString(s, `id=""`)
}

var untrustedIDRe = regexp.MustCompile(`id="[0-9a-f]{1,32}"`)

// cleanURLText drops control and bidi characters from an address shown
// in a prompt, keeping its full length (the card says how much it cut).
func cleanURLText(s string) string {
	if len(s) > 64<<10 {
		s = s[:64<<10]
	}
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u200e' || r == '\u200f' || r == '\u061c' || r == utf8.RuneError {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}
