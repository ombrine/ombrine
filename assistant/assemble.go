package assistant

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// assembler builds the assistant message of one streamed response with
// the size limits: text, number of tool calls and argument bytes.
type assembler struct {
	lim   Limits
	emit  func(Event)
	parts []Part
	text  int // total text bytes
	calls int
	// open text part being appended to (index into parts, -1: none)
	cur int
	// buf holds the text of part bufIdx: deltas are appended in O(1)
	// amortized (Part.Text is the builder's string, which later writes
	// never change), not by re-concatenating the whole text.
	buf    strings.Builder
	bufIdx int
	// opaque counts the bytes of provider state and signatures kept for
	// replay (bounded by maxOpaque).
	opaque int
	// emitted reports whether any output reached the caller (a failed
	// call can be retried transparently only if not).
	emitted bool
}

func newAssembler(lim Limits, emit func(Event)) *assembler {
	return &assembler{lim: lim, emit: emit, cur: -1, bufIdx: -1}
}

// addText appends a text delta.
func (a *assembler) addText(s string) error {
	if s == "" {
		return nil
	}
	if a.text+len(s) > a.lim.MaxText {
		return ErrTooLarge
	}
	a.text += len(s)
	if a.cur < 0 || a.cur >= len(a.parts) || a.parts[a.cur].Kind != PartText {
		a.parts = append(a.parts, Part{Kind: PartText})
		a.cur = len(a.parts) - 1
	}
	if a.bufIdx != a.cur {
		a.buf = strings.Builder{}
		a.buf.WriteString(a.parts[a.cur].Text)
		a.bufIdx = a.cur
	}
	a.buf.WriteString(s)
	a.parts[a.cur].Text = a.buf.String()
	if a.emit != nil {
		a.emitted = true
		a.emit(Event{Kind: EvText, Text: s})
	}
	return nil
}

// breakText ends the current text part (a new block starts).
func (a *assembler) breakText() { a.cur = -1 }

// pendingCall is a tool call whose arguments are still streaming.
type pendingCall struct {
	id, name string
	args     strings.Builder
	sig      string
	started  bool
}

// startCall reserves a slot for a tool call (bounded count).
func (a *assembler) startCall(id, name string) (*pendingCall, error) {
	if a.calls >= a.lim.MaxCalls {
		return nil, ErrTooLarge
	}
	a.calls++
	pc := &pendingCall{id: id, name: name}
	a.announce(pc)
	return pc, nil
}

func (a *assembler) announce(pc *pendingCall) {
	if !pc.started && pc.name != "" && a.emit != nil {
		pc.started = true
		a.emitted = true
		a.emit(Event{Kind: EvToolStart, Name: pc.name})
	}
}

// addArgs appends an argument fragment.
func (a *assembler) addArgs(pc *pendingCall, frag string) error {
	if pc.args.Len()+len(frag) > a.lim.MaxArgs {
		return ErrTooLarge
	}
	pc.args.WriteString(frag)
	return nil
}

// finishCall appends the completed call to the message.
func (a *assembler) finishCall(pc *pendingCall) {
	a.announce(pc)
	a.cur = -1
	a.parts = append(a.parts, Part{Kind: PartToolCall, Sig: pc.sig, Call: &ToolCall{ID: pc.id, Name: pc.name, Args: normArgs(pc.args.String())}})
}

// addCall appends a call that arrived whole.
func (a *assembler) addCall(id, name string, args json.RawMessage, sig string) error {
	pc, err := a.startCall(id, name)
	if err != nil {
		return err
	}
	if len(args) > a.lim.MaxArgs {
		return ErrTooLarge
	}
	pc.args.Write(args)
	pc.sig = sig
	a.finishCall(pc)
	return nil
}

// maxOpaque bounds the provider state (reasoning items, thinking blocks,
// signatures) one response may leave for replay: it is sent back on
// every later turn.
func (a *assembler) maxOpaque() int { return 4 * a.lim.MaxText }

// chargeOpaque counts n bytes of replayed state.
func (a *assembler) chargeOpaque(n int) error {
	if a.opaque+n > a.maxOpaque() {
		return ErrTooLarge
	}
	a.opaque += n
	return nil
}

// addOpaque appends provider state to replay.
func (a *assembler) addOpaque(api API, raw []byte) error {
	if err := a.chargeOpaque(len(raw)); err != nil {
		return err
	}
	a.addReplay(api, raw)
	return nil
}

// addReplay appends provider state that only repeats content already
// counted against MaxText and MaxArgs (a Responses message or call item).
func (a *assembler) addReplay(api API, raw []byte) {
	a.cur = -1
	a.parts = append(a.parts, Part{Kind: PartOpaque, API: api, Raw: append(json.RawMessage(nil), raw...)})
}

// message returns the assembled message; tool calls without an id get one.
func (a *assembler) message(model string) Message {
	m := Message{Role: RoleAssistant, Parts: a.parts, Model: model}
	for i := range m.Parts {
		if c := m.Parts[i].Call; c != nil && c.ID == "" {
			c.ID = newCallID()
		}
	}
	return m
}

// normArgs returns s as a JSON object: "" becomes {}; anything that is not
// a JSON object is kept as a string under "_raw" so the tool reports a
// clear error and the call can still be replayed to the provider.
func normArgs(s string) json.RawMessage {
	s = strings.TrimSpace(s)
	if s == "" {
		return json.RawMessage("{}")
	}
	if s[0] == '{' && json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(map[string]string{"_raw": s})
	return b
}

// newCallID returns a random tool call id (9 alphanumerics: Mistral's
// format, accepted everywhere).
func newCallID() string {
	var b [9]byte
	_, _ = rand.Read(b[:])
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for i := range b {
		b[i] = alpha[int(b[i])%len(alpha)]
	}
	return string(b[:])
}

// randomHex returns n random bytes, hex-encoded.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// argsObject decodes a call's arguments for replay (always an object).
func argsObject(raw json.RawMessage) json.RawMessage {
	raw = normArgs(string(raw))
	return raw
}
