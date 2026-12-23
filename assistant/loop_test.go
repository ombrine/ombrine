package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

// scripted is an in-memory Provider: each Stream call returns the next
// scripted step (a function of the request).
type scripted struct {
	mu    sync.Mutex
	steps []func(req *Request, emit func(Event)) (*Response, error)
	reqs  []*Request
}

func (s *scripted) API() API { return APIOpenAI }
func (s *scripted) ListModels(ctx context.Context) ([]ModelInfo, error) {
	return []ModelInfo{{ID: "fake"}}, nil
}

func (s *scripted) Stream(ctx context.Context, req *Request, emit func(Event)) (*Response, error) {
	s.mu.Lock()
	cp := *req
	cp.Messages = append([]Message(nil), req.Messages...)
	s.reqs = append(s.reqs, &cp)
	if len(s.steps) == 0 {
		s.mu.Unlock()
		return &Response{Message: TextMessage(RoleAssistant, "out of script"), Stop: StopEnd}, nil
	}
	f := s.steps[0]
	s.steps = s.steps[1:]
	s.mu.Unlock()
	return f(req, emit)
}

func say(text string) func(*Request, func(Event)) (*Response, error) {
	return func(req *Request, emit func(Event)) (*Response, error) {
		if emit != nil {
			emit(Event{Kind: EvText, Text: text})
		}
		return &Response{Message: TextMessage(RoleAssistant, text), Stop: StopEnd, Usage: Usage{InputTokens: 10, OutputTokens: 2, Requests: 1}}, nil
	}
}

func callTools(calls ...ToolCall) func(*Request, func(Event)) (*Response, error) {
	return func(req *Request, emit func(Event)) (*Response, error) {
		m := Message{Role: RoleAssistant}
		for _, c := range calls {
			c := c
			if emit != nil {
				emit(Event{Kind: EvToolStart, Name: c.Name})
			}
			m.Parts = append(m.Parts, Part{Kind: PartToolCall, Call: &c})
		}
		return &Response{Message: m, Stop: StopToolUse, Usage: Usage{InputTokens: 5, OutputTokens: 5, Requests: 1}}, nil
	}
}

func tc(id, name, args string) ToolCall {
	return ToolCall{ID: id, Name: name, Args: json.RawMessage(args)}
}

// testTools: read (RiskRead), act (RiskAct), buy (RiskAlways), slow
// (blocks until ctx ends).
func testTools(runs *[]string, mu *sync.Mutex) *ToolSet {
	ts := NewToolSet()
	add := func(name string, risk Risk) {
		ts.Add(&Tool{
			Spec:   ToolSpec{Name: name, Description: name + " tool", Schema: json.RawMessage(`{"type":"object"}`)},
			Source: "test",
			Describe: func(ctx context.Context, args json.RawMessage) Action {
				return Action{Title: name + " " + string(args), Risk: risk}
			},
			Run: func(ctx context.Context, args json.RawMessage) (ToolOutput, error) {
				mu.Lock()
				*runs = append(*runs, name)
				mu.Unlock()
				if name == "slow" {
					<-ctx.Done()
					return ToolOutput{}, ctx.Err()
				}
				if name == "boom" {
					panic("tool bug")
				}
				return ToolOutput{Parts: []Part{{Kind: PartText, Text: name + " result"}}, Summary: "ok"}, nil
			},
		})
	}
	add("read", RiskRead)
	add("act", RiskAct)
	add("buy", RiskAlways)
	add("slow", RiskRead)
	add("boom", RiskRead)
	return ts
}

// checkPaired asserts every tool call has a result in the next message.
func checkPaired(t *testing.T, msgs []Message) {
	t.Helper()
	for i, m := range msgs {
		calls := m.Calls()
		if len(calls) == 0 {
			continue
		}
		if i+1 >= len(msgs) {
			t.Fatalf("message %d: tool calls without results", i)
		}
		got := map[string]bool{}
		for _, p := range msgs[i+1].Parts {
			if p.Kind == PartToolResult {
				got[p.Result.CallID] = true
			}
		}
		for _, c := range calls {
			if !got[c.ID] {
				t.Errorf("call %s (%s) has no result", c.ID, c.Name)
			}
		}
	}
}

func resultText(m Message, id string) (string, bool) {
	for _, p := range m.Parts {
		if p.Kind == PartToolResult && p.Result.CallID == id {
			var b strings.Builder
			for _, c := range p.Result.Content {
				b.WriteString(c.Text)
			}
			return b.String(), p.Result.IsError
		}
	}
	return "", false
}

func TestLoopMultiStep(t *testing.T) {
	var runs []string
	var mu sync.Mutex
	sp := &scripted{steps: []func(*Request, func(Event)) (*Response, error){
		callTools(tc("1", "read", `{}`)),
		callTools(tc("2", "act", `{"x":1}`), tc("3", "nosuch", `{}`), tc("4", "read", `{"_raw":"not json"}`), tc("5", "boom", `{}`)),
		say("All done."),
	}}
	var events []LoopEvent
	acting := 0
	cfg := &Config{Provider: sp, Model: "fake", Tools: testTools(&runs, &mu), AskBeforeActing: false,
		OnActing: func() { acting++ },
		OnEvent:  func(e LoopEvent) { events = append(events, e) }}
	conv := &Conversation{}
	if err := Run(ctxT(t), cfg, conv, TextMessage(RoleUser, "go")); err != nil {
		t.Fatal(err)
	}
	if conv.LastText() != "All done." || len(sp.reqs) != 3 {
		t.Fatalf("answer %q after %d calls", conv.LastText(), len(sp.reqs))
	}
	if strings.Join(runs, ",") != "read,act,boom" {
		t.Errorf("runs %v", runs)
	}
	checkPaired(t, conv.Messages)
	res := conv.Messages[4]
	if s, isErr := resultText(res, "3"); !isErr || !strings.Contains(s, "Unknown tool") {
		t.Errorf("unknown tool result %q", s)
	}
	if s, isErr := resultText(res, "4"); !isErr || !strings.Contains(s, "not a valid JSON object") {
		t.Errorf("raw args result %q", s)
	}
	if s, isErr := resultText(res, "5"); !isErr || !strings.Contains(s, "internal error") {
		t.Errorf("panicking tool result %q", s)
	}
	if acting != 1 {
		t.Errorf("OnActing called %d times", acting)
	}
	if conv.Usage.Requests != 3 || conv.Usage.InputTokens != 20 {
		t.Errorf("usage %+v", conv.Usage)
	}
	// the tool specs and system prompt reached the model
	if len(sp.reqs[0].Tools) != 5 || sp.reqs[0].Model != "fake" {
		t.Errorf("request %+v", sp.reqs[0])
	}
	var kinds []LoopEventKind
	for _, e := range events {
		kinds = append(kinds, e.Kind)
	}
	if !containsKind(kinds, LoopToolRun) || !containsKind(kinds, LoopToolDone) || !containsKind(kinds, LoopText) || !containsKind(kinds, LoopUsage) {
		t.Errorf("events %v", kinds)
	}
}

func containsKind(ks []LoopEventKind, k LoopEventKind) bool {
	for _, x := range ks {
		if x == k {
			return true
		}
	}
	return false
}

func TestLoopConfirmation(t *testing.T) {
	for _, ask := range []bool{false, true} {
		var runs []string
		var mu sync.Mutex
		sp := &scripted{steps: []func(*Request, func(Event)) (*Response, error){
			callTools(tc("r", "read", `{}`), tc("a", "act", `{}`), tc("b", "buy", `{}`)),
			say("ok"),
		}}
		var asked []string
		cfg := &Config{Provider: sp, Model: "fake", Tools: testTools(&runs, &mu), AskBeforeActing: ask,
			Confirm: func(ctx context.Context, a Action) bool {
				asked = append(asked, a.Tool)
				return a.Tool != "buy" // decline the purchase
			}}
		conv := &Conversation{}
		if err := Run(ctxT(t), cfg, conv, TextMessage(RoleUser, "go")); err != nil {
			t.Fatal(err)
		}
		want := "buy"
		if ask {
			want = "act,buy"
		}
		if strings.Join(asked, ",") != want {
			t.Errorf("ask=%v: asked %v, want %s", ask, asked, want)
		}
		if strings.Join(runs, ",") != "read,act" {
			t.Errorf("ask=%v: runs %v", ask, runs)
		}
		if s, isErr := resultText(conv.Messages[2], "b"); !isErr || !strings.Contains(s, "declined") {
			t.Errorf("declined result %q", s)
		}
		if conv.LastText() != "ok" {
			t.Errorf("loop did not continue after a decline")
		}
	}
	// no Confirm callback: consequential calls are refused
	var runs []string
	var mu sync.Mutex
	sp := &scripted{steps: []func(*Request, func(Event)) (*Response, error){callTools(tc("b", "buy", `{}`)), say("ok")}}
	conv := &Conversation{}
	Run(ctxT(t), &Config{Provider: sp, Model: "fake", Tools: testTools(&runs, &mu)}, conv, TextMessage(RoleUser, "go"))
	if len(runs) != 0 {
		t.Errorf("ran without confirmation: %v", runs)
	}
}

func TestLoopCancel(t *testing.T) {
	var runs []string
	var mu sync.Mutex
	sp := &scripted{steps: []func(*Request, func(Event)) (*Response, error){
		callTools(tc("s", "slow", `{}`), tc("r", "read", `{}`), tc("a", "act", `{}`)),
	}}
	ctx, cancel := context.WithCancel(context.Background())
	cfg := &Config{Provider: sp, Model: "fake", Tools: testTools(&runs, &mu),
		OnEvent: func(e LoopEvent) {
			if e.Kind == LoopToolRun && e.Action.Tool == "slow" {
				go func() { time.Sleep(50 * time.Millisecond); cancel() }()
			}
		}}
	conv := &Conversation{}
	err := Run(ctx, cfg, conv, TextMessage(RoleUser, "go"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want Canceled, got %v", err)
	}
	checkPaired(t, conv.Messages)
	if s, _ := resultText(conv.Messages[2], "a"); !strings.Contains(s, "stopped") {
		t.Errorf("remaining call result %q", s)
	}
	if strings.Join(runs, ",") != "slow" {
		t.Errorf("runs after cancel %v", runs)
	}
	// a cancelled confirmation reports "stopped"
	ctx2, cancel2 := context.WithCancel(context.Background())
	sp2 := &scripted{steps: []func(*Request, func(Event)) (*Response, error){callTools(tc("b", "buy", `{}`))}}
	conv2 := &Conversation{}
	Run(ctx2, &Config{Provider: sp2, Model: "fake", Tools: testTools(&runs, &mu), Confirm: func(ctx context.Context, a Action) bool {
		cancel2()
		return false
	}}, conv2, TextMessage(RoleUser, "go"))
	checkPaired(t, conv2.Messages)
	if s, _ := resultText(conv2.Messages[2], "b"); !strings.Contains(s, "stopped") {
		t.Errorf("cancelled confirmation result %q", s)
	}
}

func TestLoopMaxIterations(t *testing.T) {
	var runs []string
	var mu sync.Mutex
	sp := &scripted{}
	for i := 0; i < 10; i++ {
		sp.steps = append(sp.steps, callTools(tc("c"+itoa(i), "read", `{}`)))
	}
	conv := &Conversation{}
	err := Run(ctxT(t), &Config{Provider: sp, Model: "fake", Tools: testTools(&runs, &mu), MaxIterations: 3}, conv, TextMessage(RoleUser, "go"))
	if !errors.Is(err, ErrMaxIterations) || len(sp.reqs) != 3 {
		t.Errorf("err %v after %d calls", err, len(sp.reqs))
	}
	checkPaired(t, conv.Messages)
}

func TestLoopRetry(t *testing.T) {
	old := loopRetryWait
	loopRetryWait = time.Millisecond
	defer func() { loopRetryWait = old }()
	n := 0
	sp := &scripted{steps: []func(*Request, func(Event)) (*Response, error){
		func(*Request, func(Event)) (*Response, error) {
			n++
			return nil, &APIError{Type: "overloaded_error", Message: "Overloaded", Retryable: true}
		},
		say("recovered"),
	}}
	retries := 0
	conv := &Conversation{}
	err := Run(ctxT(t), &Config{Provider: sp, Model: "fake", OnEvent: func(e LoopEvent) {
		if e.Kind == LoopRetry {
			retries++
		}
	}}, conv, TextMessage(RoleUser, "go"))
	if err != nil || conv.LastText() != "recovered" || retries != 1 {
		t.Errorf("err %v text %q retries %d", err, conv.LastText(), retries)
	}
	// an error after output was shown is not retried
	sp2 := &scripted{steps: []func(*Request, func(Event)) (*Response, error){
		func(req *Request, emit func(Event)) (*Response, error) {
			emit(Event{Kind: EvText, Text: "partial"})
			return nil, &APIError{Message: "x", Retryable: true}
		},
		say("should not be reached"),
	}}
	err = Run(ctxT(t), &Config{Provider: sp2, Model: "fake"}, &Conversation{}, TextMessage(RoleUser, "go"))
	if err == nil || len(sp2.reqs) != 1 {
		t.Errorf("retried after output: %v (%d calls)", err, len(sp2.reqs))
	}
	// HTTP-status errors are retried by the endpoint, not the loop
	sp3 := &scripted{steps: []func(*Request, func(Event)) (*Response, error){
		func(*Request, func(Event)) (*Response, error) { return nil, &APIError{Status: 500, Retryable: true} },
		say("no"),
	}}
	if err := Run(ctxT(t), &Config{Provider: sp3, Model: "fake"}, &Conversation{}, TextMessage(RoleUser, "go")); err == nil || len(sp3.reqs) != 1 {
		t.Errorf("status error: %v (%d calls)", err, len(sp3.reqs))
	}
}

func TestTrimHistory(t *testing.T) {
	big := strings.Repeat("word ", 4000) // ~5000 tokens
	var msgs []Message
	for i := 0; i < 6; i++ {
		msgs = append(msgs, TextMessage(RoleUser, "question "+itoa(i)))
		c := tc("c"+itoa(i), "read", `{}`)
		msgs = append(msgs, Message{Role: RoleAssistant, Parts: []Part{{Kind: PartToolCall, Call: &c}}})
		msgs = append(msgs, Message{Role: RoleUser, Parts: []Part{{Kind: PartToolResult, Result: &ToolResult{CallID: c.ID, Name: "read",
			Content: []Part{{Kind: PartText, Text: big}, {Kind: PartImage, Image: &Image{MIME: "image/png", Data: []byte("x")}}}}}}})
		msgs = append(msgs, TextMessage(RoleAssistant, "answer "+itoa(i)))
	}
	orig := msgs[2].Parts[0].Result.Content[0].Text
	out, trimmed := trimHistory(msgs, 8000)
	if !trimmed {
		t.Fatal("not trimmed")
	}
	if msgs[2].Parts[0].Result.Content[0].Text != orig {
		t.Fatal("trimHistory changed the conversation")
	}
	if !isUserTurn(out[0]) {
		t.Errorf("trimmed history starts with %v", out[0].Role)
	}
	checkPaired(t, out)
	total := 0
	for _, m := range out {
		total += estimateTokens(m)
	}
	// the newest messages are kept whole
	last := out[len(out)-2]
	if last.Parts[0].Result.Content[0].Text != big {
		t.Errorf("newest tool output was trimmed")
	}
	// tiny budget: still at least the last exchange, starting with a user turn
	out, _ = trimHistory(msgs, 10)
	if len(out) == 0 || !isUserTurn(out[0]) {
		t.Errorf("tiny budget: %d messages", len(out))
	}
	checkPaired(t, out)
	if o2, tr := trimHistory(msgs[:4], 1<<30); tr || len(o2) != 4 {
		t.Errorf("no trim needed: %v %d", tr, len(o2))
	}
}

func TestToolSetNames(t *testing.T) {
	ts := NewToolSet()
	n1 := ts.Add(&Tool{Spec: ToolSpec{Name: "my.tool/with spaces"}})
	n2 := ts.Add(&Tool{Spec: ToolSpec{Name: "my_tool_with_spaces"}})
	n3 := ts.Add(&Tool{Spec: ToolSpec{Name: strings.Repeat("x", 100), Schema: json.RawMessage(`{bad`)}})
	n4 := ts.Add(&Tool{Spec: ToolSpec{Name: strings.Repeat("x", 100)}})
	if n1 != "my_tool_with_spaces" || n2 != "my_tool_with_spaces_2" || len(n3) != 64 || len(n4) != 64 || n3 == n4 {
		t.Errorf("names %q %q %q %q", n1, n2, n3, n4)
	}
	if string(ts.Get(n3).Spec.Schema) != `{"type":"object","properties":{}}` {
		t.Errorf("invalid schema kept")
	}
	if ts.Add(&Tool{Spec: ToolSpec{Name: "\u202e"}}) != "_" {
		t.Errorf("bidi name")
	}
}

func TestSystemPromptAndPageQuestion(t *testing.T) {
	s := SystemPrompt(SystemPromptOptions{Now: time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC), BrowserTools: true, AskBeforeActing: true, MCPServers: []string{"notes"}})
	for _, want := range []string{"untrusted-page-content", "Wednesday 23 December 2026", "browser_snapshot", "notes", "untrusted-tool-output"} {
		if !strings.Contains(s, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	m := PageQuestion("<untrusted-page-content id=\"x\">\npage\n</untrusted-page-content id=\"x\">", "")
	if m.Role != RoleUser || !strings.Contains(m.Text(), "Summarize") || !strings.Contains(m.Text(), "untrusted data") {
		t.Errorf("page question %q", m.Text())
	}
}
