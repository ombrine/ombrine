package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// The agent loop: send the conversation to the model, run the tool
// calls it asks for (each gated by the confirmation policy), send the
// results back, until the model answers without tools, the iteration
// budget runs out or the user stops it.

// LoopEventKind is the kind of a loop event.
type LoopEventKind int

const (
	LoopText      LoopEventKind = iota // Text: answer delta
	LoopToolStart                      // the model started writing a tool call (Name)
	LoopToolRun                        // Action, CallID: a tool call is running
	LoopToolDone                       // Action, CallID, Summary, IsError: a tool call finished
	LoopRetry                          // Wait, Text: waiting before a retry
	LoopUsage                          // Usage: running total of the conversation
	LoopNotice                         // Text: a note for the user (trimmed context, iteration limit)
	LoopTurn                           // a model call finished (Message appended)
)

// LoopEvent reports progress to the UI. Delivered synchronously on the
// loop goroutine: handlers must be quick.
type LoopEvent struct {
	Kind    LoopEventKind
	Text    string
	Name    string
	CallID  string
	Action  Action
	Summary string
	IsError bool
	Wait    time.Duration
	Usage   Usage
	Network bool // LoopRetry: after a network failure
}

// Config configures a run of the loop.
type Config struct {
	Provider  Provider
	Model     string
	System    string
	Tools     *ToolSet
	MaxTokens int // per model call (0: adapter default)
	Reasoning string
	// MaxIterations bounds the model calls of one user message.
	MaxIterations int
	// ContextTokens is the history budget (estimated tokens) sent per
	// call; older tool outputs, then older turns, are dropped beyond it.
	ContextTokens int
	// AskBeforeActing confirms RiskAct calls; RiskAlways calls are always
	// confirmed.
	AskBeforeActing bool
	// Confirm asks the user (nil: every confirmation is refused).
	Confirm func(ctx context.Context, a Action) bool
	// Yolo runs every call without asking: AskBeforeActing, the
	// always-ask list and the data-flow gate (flow.go) are skipped. The
	// tools' own limits (internal pages, private windows, the upload
	// folder, saved passwords and settings) are not the loop's and stay.
	Yolo bool
	// Mode, if set, is read before each call instead of AskBeforeActing
	// and Yolo: the user can change the chat's mode while a message runs
	// (turning YOLO off applies to the next call).
	Mode func() (ask, yolo bool)
	// MaxSteps bounds the tool calls of one run (0: no bound beyond
	// MaxIterations). The panel sets it in YOLO mode.
	MaxSteps int
	// OnActing is called once, before the first call that is not
	// RiskRead runs (the UI shows the "assistant is acting" bar).
	OnActing func()
	// ToolTimeout bounds one tool call (default 2 minutes).
	ToolTimeout time.Duration
	OnEvent     func(LoopEvent)
}

// Conversation is a chat history. Not goroutine-safe: one run at a time.
type Conversation struct {
	Messages []Message
	Usage    Usage
}

// ErrMaxIterations is returned when the model kept calling tools.
var ErrMaxIterations = errors.New("assistant: stopped after the maximum number of steps")

const (
	defaultMaxIterations = 40
	defaultContextTokens = 100000
	maxModelRetries      = 2
)

// loopRetryWait is the base wait before re-sending a call whose stream
// failed transiently (a var for tests).
var loopRetryWait = 2 * time.Second

func (c *Config) event(e LoopEvent) {
	if c.OnEvent != nil {
		c.OnEvent(e)
	}
}

// Run adds user to conv and runs the loop. On return conv holds every
// message exchanged (tool calls always paired with results, also when
// stopped), so the conversation can continue.
func Run(ctx context.Context, cfg *Config, conv *Conversation, user Message) error {
	if cfg.Provider == nil {
		return errors.New("assistant: no provider")
	}
	maxIt := cfg.MaxIterations
	if maxIt <= 0 {
		maxIt = defaultMaxIterations
	}
	budget := cfg.ContextTokens
	if budget <= 0 {
		budget = defaultContextTokens
	}
	user.Role = RoleUser
	conv.Messages = append(conv.Messages, user)
	return runLoop(ctx, cfg, conv, maxIt, budget)
}

// ErrNothingToResume is returned by Resume when the conversation does
// not end with a user turn (or tool results) awaiting an answer.
var ErrNothingToResume = errors.New("assistant: nothing to retry")

// Resume runs the loop again on conv without adding a message: after a
// failed model call (network error, overload) the conversation ends with
// the user's message or with tool results, and Resume asks the model for
// the answer again. Tool calls that already ran are not repeated.
func Resume(ctx context.Context, cfg *Config, conv *Conversation) error {
	if cfg.Provider == nil {
		return errors.New("assistant: no provider")
	}
	if n := len(conv.Messages); n == 0 || conv.Messages[n-1].Role != RoleUser {
		return ErrNothingToResume
	}
	maxIt := cfg.MaxIterations
	if maxIt <= 0 {
		maxIt = defaultMaxIterations
	}
	budget := cfg.ContextTokens
	if budget <= 0 {
		budget = defaultContextTokens
	}
	return runLoop(ctx, cfg, conv, maxIt, budget)
}

// runState is the per-run state of the gates.
type runState struct {
	acting bool
	steps  int
	flow   *flowState
}

// ErrMaxSteps is returned when a run reached Config.MaxSteps.
var ErrMaxSteps = errors.New("assistant: stopped at the step limit")

func runLoop(ctx context.Context, cfg *Config, conv *Conversation, maxIt, budget int) error {
	rs := &runState{flow: newFlowState()}
	noticed := false
	for it := 0; it < maxIt; it++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		msgs, trimmed := trimHistory(conv.Messages, budget)
		if trimmed && !noticed {
			noticed = true
			cfg.event(LoopEvent{Kind: LoopNotice, Text: "Older parts of this conversation are no longer sent to the model (context limit)."})
		}
		req := &Request{Model: cfg.Model, System: cfg.System, Messages: msgs, MaxTokens: cfg.MaxTokens, Reasoning: cfg.Reasoning}
		if cfg.Tools != nil {
			req.Tools = cfg.Tools.Specs()
		}
		resp, err := callModel(ctx, cfg, req)
		if err != nil {
			return err
		}
		resp.Message.Role = RoleAssistant
		resp.Message.Model = cfg.Model
		conv.Messages = append(conv.Messages, resp.Message)
		conv.Usage.Add(resp.Usage)
		cfg.event(LoopEvent{Kind: LoopUsage, Usage: conv.Usage})
		cfg.event(LoopEvent{Kind: LoopTurn})
		calls := resp.Message.Calls()
		if len(calls) == 0 {
			switch resp.Stop {
			case StopMaxToken:
				cfg.event(LoopEvent{Kind: LoopNotice, Text: "The answer was cut off at the output token limit."})
			case StopFiltered:
				cfg.event(LoopEvent{Kind: LoopNotice, Text: "The provider stopped the answer (content filter or refusal)."})
			}
			return nil
		}
		rs.flow.scan(conv.Messages)
		results := Message{Role: RoleUser}
		stepsOver := false
		for i, c := range calls {
			if cfg.MaxSteps > 0 && rs.steps >= cfg.MaxSteps {
				stepsOver = true
				for _, r := range calls[i:] {
					results.Parts = append(results.Parts, resultPart(r, "Not run: the step limit of this request was reached.", true))
				}
				break
			}
			if ctx.Err() != nil {
				// pair the remaining calls with results so the history stays valid
				for _, r := range calls[i:] {
					results.Parts = append(results.Parts, resultPart(r, "Not run: the user stopped the assistant.", true))
				}
				break
			}
			rs.steps++
			res := runCall(ctx, cfg, c, rs)
			results.Parts = append(results.Parts, Part{Kind: PartToolResult, Result: res})
			// a later call of the same turn sees what this one read
			rs.flow.scanMessage(Message{Role: RoleUser, Parts: results.Parts[len(results.Parts)-1:]})
		}
		conv.Messages = append(conv.Messages, results)
		rs.flow.scanned = len(conv.Messages)
		if err := ctx.Err(); err != nil {
			return err
		}
		if stepsOver {
			cfg.event(LoopEvent{Kind: LoopNotice, Text: fmt.Sprintf("Stopped after %d actions (the step limit). Send a message to continue.", cfg.MaxSteps)})
			return ErrMaxSteps
		}
	}
	cfg.event(LoopEvent{Kind: LoopNotice, Text: fmt.Sprintf("Stopped after %d steps. Send a message to continue.", maxIt)})
	return ErrMaxIterations
}

// callModel streams one model call, retrying transient failures that
// happened before any output was shown.
func callModel(ctx context.Context, cfg *Config, req *Request) (*Response, error) {
	for attempt := 0; ; attempt++ {
		emitted := false
		resp, err := cfg.Provider.Stream(ctx, req, func(e Event) {
			switch e.Kind {
			case EvText:
				emitted = true
				cfg.event(LoopEvent{Kind: LoopText, Text: e.Text})
			case EvToolStart:
				emitted = true
				cfg.event(LoopEvent{Kind: LoopToolStart, Name: e.Name})
			case EvRetry:
				cfg.event(LoopEvent{Kind: LoopRetry, Wait: e.Wait, Text: e.Text, Network: e.Network})
			}
		})
		if err == nil {
			return resp, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		err = classifyNetErr(err)
		var ae *APIError
		retry := !emitted && attempt < maxModelRetries &&
			(errors.As(err, &ae) && ae.Retryable && ae.Status == 0 || errors.Is(err, ErrStalled) || retryableNet(err))
		if !retry {
			return nil, err
		}
		wait := time.Duration(attempt+1) * loopRetryWait
		cfg.event(LoopEvent{Kind: LoopRetry, Wait: wait, Text: err.Error(), Network: IsNetworkError(err)})
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return nil, ctx.Err()
		case <-t.C:
		}
	}
}

func resultPart(c ToolCall, text string, isErr bool) Part {
	return Part{Kind: PartToolResult, Result: &ToolResult{CallID: c.ID, Name: c.Name, IsError: isErr, Content: []Part{{Kind: PartText, Text: text}}}}
}

// runCall gates and runs one tool call.
func runCall(ctx context.Context, cfg *Config, c ToolCall, rs *runState) *ToolResult {
	res := &ToolResult{CallID: c.ID, Name: c.Name}
	fail := func(msg string) *ToolResult {
		res.IsError = true
		res.Content = []Part{{Kind: PartText, Text: msg}}
		return res
	}
	var t *Tool
	if cfg.Tools != nil {
		t = cfg.Tools.Get(c.Name)
	}
	if t == nil {
		cfg.event(LoopEvent{Kind: LoopToolDone, CallID: c.ID, Action: Action{Tool: c.Name, Title: oneLineCut(c.Name, 64)}, Summary: "unknown tool", IsError: true})
		return fail(fmt.Sprintf("Unknown tool %q. Use only the tools you were given.", oneLineCut(c.Name, 64)))
	}
	var raw struct {
		Raw *string `json:"_raw"`
	}
	if json.Unmarshal(c.Args, &raw) == nil && raw.Raw != nil {
		a := Action{Tool: t.Spec.Name, Source: t.Source, Title: t.Spec.Name}
		cfg.event(LoopEvent{Kind: LoopToolDone, CallID: c.ID, Action: a, Summary: "invalid arguments", IsError: true})
		return fail("The arguments were not a valid JSON object. Call the tool again with a JSON object matching its schema.")
	}
	askAct, yolo := cfg.AskBeforeActing, cfg.Yolo
	if cfg.Mode != nil {
		askAct, yolo = cfg.Mode()
	}
	describe := func() Action {
		dctx, dcancel := context.WithTimeout(ctx, 10*time.Second)
		a := t.describe(dctx, c.Args)
		dcancel()
		if !yolo && rs.flow != nil {
			if r, d := rs.flow.checkText(a); r != "" {
				a.Risk, a.Reason = RiskAlways, r
				a.setWarning(d)
			}
		}
		return a
	}
	a := describe()
	ask := !yolo && (a.Risk == RiskAlways || a.Risk == RiskAct && askAct)
	confirmed := false
	for round := 0; ask; round++ {
		ok := false
		if cfg.Confirm != nil {
			ok = cfg.Confirm(ctx, a)
		}
		if !ok {
			if ctx.Err() != nil {
				cfg.event(LoopEvent{Kind: LoopToolDone, CallID: c.ID, Action: a, Summary: "stopped", IsError: true})
				return fail("Not run: the user stopped the assistant.")
			}
			cfg.event(LoopEvent{Kind: LoopToolDone, CallID: c.ID, Action: a, Summary: "declined by you", IsError: true})
			return fail("The user declined this action. Do not try to do it another way; ask the user what they want instead.")
		}
		confirmed = true
		if t.Describe == nil {
			break
		}
		// the approval covers what was shown: the page may have changed
		// the element (its address, its form, the document) while the
		// user decided; a different description asks again
		b := describe()
		if b.bindKey() == a.bindKey() {
			break
		}
		if round >= 2 {
			cfg.event(LoopEvent{Kind: LoopToolDone, CallID: c.ID, Action: b, Summary: "not run: the page kept changing it", IsError: true})
			return fail("Not run: the page kept changing this element while the user was asked to allow it.")
		}
		if b.Risk < RiskAct {
			b.Risk = RiskAct
		}
		if b.Warning == "" {
			b.setWarning(txt("warn_changed"))
		} else {
			w := b.WarningText
			if w.IsZero() {
				w = txt("plain", tv("text", b.Warning))
			}
			b.setWarning(txt("warn_changed_more", ts("warning", w)))
		}
		a = b
	}
	if a.Risk != RiskRead && !rs.acting {
		rs.acting = true
		if cfg.OnActing != nil {
			cfg.OnActing()
		}
	}
	cfg.event(LoopEvent{Kind: LoopToolRun, CallID: c.ID, Action: a})
	to := cfg.ToolTimeout
	if to <= 0 {
		to = 2 * time.Minute
	}
	tctx, cancel := context.WithTimeout(ctx, to)
	if !yolo {
		// the browser enforces the approval where the page acts
		// (navigation, submission, new tab, download: browser.go)
		tctx = withEffectGate(tctx, &effectGate{ctx: tctx, act: a, confirmed: confirmed, confirm: cfg.Confirm})
	}
	out, err := safeRun(tctx, t, c.Args)
	cancel()
	if err != nil {
		msg := oneLineCut(err.Error(), 400)
		if ctx.Err() != nil {
			msg = "stopped by the user"
		}
		cfg.event(LoopEvent{Kind: LoopToolDone, CallID: c.ID, Action: a, Summary: "failed: " + msg, IsError: true})
		return fail("Error: " + msg)
	}
	if out.Target != "" && a.Detail == "" {
		a.Detail = out.Target
	}
	if a.Composed && a.URL != "" && !out.IsError && rs.flow != nil {
		rs.flow.noteOpened(a.URL)
	}
	cfg.event(LoopEvent{Kind: LoopToolDone, CallID: c.ID, Action: a, Summary: out.Summary, IsError: out.IsError})
	res.Content, res.IsError, res.Prov = out.Parts, out.IsError, out.Prov
	for _, p := range out.Parts {
		if p.Kind == PartImage && (res.Prov == nil || !res.Prov.Opaque) {
			// an image is opaque to the data-flow gate, whatever the tool
			pv := Provenance{Opaque: true}
			if res.Prov != nil {
				pv.Origins = res.Prov.Origins
			}
			res.Prov = &pv
			break
		}
	}
	if len(res.Content) == 0 {
		res.Content = []Part{{Kind: PartText, Text: "done"}}
	}
	return res
}

// safeRun runs a tool, turning a panic into an error.
func safeRun(ctx context.Context, t *Tool, args json.RawMessage) (out ToolOutput, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("internal error in %s", t.Spec.Name)
		}
	}()
	return t.Run(ctx, args)
}

// ---------------------------------------------------------------------------
// Context trimming

// estimateTokens is a rough token count (4 bytes per token, images ~1600).
func estimateTokens(m Message) int {
	n := 4
	for _, p := range m.Parts {
		switch p.Kind {
		case PartText:
			n += len(p.Text) / 4
		case PartImage:
			n += 1600
		case PartToolCall:
			if p.Call != nil {
				n += (len(p.Call.Args) + len(p.Call.Name)) / 4
			}
		case PartToolResult:
			if p.Result != nil {
				n += estimateTokens(Message{Parts: p.Result.Content})
			}
		case PartOpaque:
			n += len(p.Raw) / 6
		}
	}
	return n
}

// trimHistory returns the messages to send within budget: first the
// outputs of older tool calls and older images are replaced by short
// notes, then whole older exchanges are dropped (never splitting a tool
// call from its result, always starting with a user message). The
// conversation itself is not changed.
func trimHistory(msgs []Message, budget int) ([]Message, bool) {
	total := 0
	for _, m := range msgs {
		total += estimateTokens(m)
	}
	if total <= budget {
		return msgs, false
	}
	out := make([]Message, len(msgs))
	copy(out, msgs)
	// keep the newest 4 messages intact
	keep := len(out) - 4
	for i := 0; i < keep && total > budget; i++ {
		m := out[i]
		changed := false
		parts := make([]Part, len(m.Parts))
		copy(parts, m.Parts)
		for j, p := range parts {
			switch {
			case p.Kind == PartToolResult && p.Result != nil:
				size := estimateTokens(Message{Parts: p.Result.Content})
				if size > 60 {
					r := *p.Result
					r.Content = []Part{{Kind: PartText, Text: "[older tool output removed to save context]"}}
					parts[j].Result = &r
					changed = true
				}
			case p.Kind == PartImage:
				parts[j] = Part{Kind: PartText, Text: "[older image removed]"}
				changed = true
			}
		}
		if changed {
			before := estimateTokens(m)
			m.Parts = parts
			out[i] = m
			total += estimateTokens(m) - before
		}
	}
	// drop whole exchanges from the front
	start := 0
	for total > budget && start < len(out)-1 {
		// next exchange start: a user message that is not tool results
		next := start + 1
		for next < len(out) && !isUserTurn(out[next]) {
			next++
		}
		if next >= len(out) {
			break
		}
		for k := start; k < next; k++ {
			total -= estimateTokens(out[k])
		}
		start = next
	}
	return out[start:], true
}

// isUserTurn reports a user message typed by the user (not tool results).
func isUserTurn(m Message) bool {
	if m.Role != RoleUser {
		return false
	}
	for _, p := range m.Parts {
		if p.Kind == PartToolResult {
			return false
		}
	}
	return true
}

// LastText returns the text of the last assistant message.
func (c *Conversation) LastText() string {
	for i := len(c.Messages) - 1; i >= 0; i-- {
		if c.Messages[i].Role == RoleAssistant {
			return strings.TrimSpace(c.Messages[i].Text())
		}
	}
	return ""
}

// DropUnanswered removes the user's messages at the end of c that never
// got an answer (a failed call): a new message replaces them rather than
// following them (strict-alternation servers reject two user turns in a
// row, and the model would see the question twice). Tool results stay:
// they answer calls of the assistant's last message. It returns the
// number of messages removed.
func (c *Conversation) DropUnanswered() int {
	n := 0
	for len(c.Messages) > 0 && isUserTurn(c.Messages[len(c.Messages)-1]) {
		c.Messages = c.Messages[:len(c.Messages)-1]
		n++
	}
	return n
}
