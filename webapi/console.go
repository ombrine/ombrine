package webapi

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/js"
)

type consoleState struct {
	indent  int
	counts  map[string]int
	timers  map[string]time.Time
	emitted int  // messages sent to the host
	dropped bool // the truncation notice was sent
}

// Console limits: a hostile page must not flood memory or the host's
// console output.
const (
	// ConsoleMaxMessageBytes caps one formatted console message.
	ConsoleMaxMessageBytes = 64 << 10
	// ConsoleMaxMessages caps the messages one window sends to the host;
	// later messages are dropped after a single notice.
	ConsoleMaxMessages = 10000
	consoleMaxIndent   = 32
	consoleMaxLabels   = 1000
	consoleMaxCell     = 256
)

// ConsoleTruncatedNotice is sent once when a window exceeds
// ConsoleMaxMessages.
const ConsoleTruncatedNotice = "console output truncated: too many messages, further output from this page is dropped"

// clipConsole truncates s to at most max bytes (at a UTF-8 boundary),
// marking the cut with "…".
func clipConsole(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max - len("…")
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}

// consoleBuf is a builder that stops growing at ConsoleMaxMessageBytes.
type consoleBuf struct {
	b    strings.Builder
	full bool
}

func (cb *consoleBuf) WriteString(s string) {
	if cb.full {
		return
	}
	if room := ConsoleMaxMessageBytes + 1 - cb.b.Len(); len(s) > room {
		s = clipConsole(s, room)
		cb.full = true
	}
	cb.b.WriteString(s)
}

func (cb *consoleBuf) WriteByte(c byte) error {
	if !cb.full {
		cb.b.WriteByte(c)
		cb.full = cb.b.Len() > ConsoleMaxMessageBytes
	}
	return nil
}

func (cb *consoleBuf) String() string { return clipConsole(cb.b.String(), ConsoleMaxMessageBytes) }

// formatConsole implements the console Formatter (%s %d %i %f %o %O %c %%).
func (w *Window) formatConsole(args []js.Value) string {
	if len(args) == 0 {
		return ""
	}
	var out consoleBuf
	rest := args
	if args[0].IsString() {
		f := args[0].StringValue()
		rest = args[1:]
		if strings.Contains(f, "%") {
			b := &out
			for i := 0; i < len(f) && !b.full; i++ {
				ch := f[i]
				if ch != '%' || i+1 >= len(f) {
					b.WriteByte(ch)
					continue
				}
				spec := f[i+1]
				switch spec {
				case '%':
					b.WriteByte('%')
					i++
					continue
				case 's', 'd', 'i', 'f', 'o', 'O', 'c':
				default:
					b.WriteByte(ch)
					continue
				}
				i++
				if spec == 'c' {
					if len(rest) > 0 {
						rest = rest[1:]
					}
					continue
				}
				if len(rest) == 0 {
					b.WriteByte('%')
					b.WriteByte(spec)
					continue
				}
				a := rest[0]
				rest = rest[1:]
				switch spec {
				case 's':
					if a.IsString() {
						b.WriteString(a.StringValue())
					} else if a.IsObject() && !a.IsCallable() {
						b.WriteString(js.Inspect(w.rt, a))
					} else {
						b.WriteString(w.consoleString(a))
					}
				case 'd', 'i':
					if a.IsObject() {
						b.WriteString("NaN")
					} else {
						f, _ := w.rt.ToNumber(a)
						if math.IsNaN(f) {
							b.WriteString("NaN")
						} else {
							b.WriteString(strconv.FormatFloat(math.Trunc(f), 'f', -1, 64))
						}
					}
				case 'f':
					f, _ := w.rt.ToNumber(a)
					b.WriteString(formatJSNumber(f))
				case 'o', 'O':
					b.WriteString(js.Inspect(w.rt, a))
				}
			}
		} else {
			out.WriteString(f)
		}
	}
	for i, a := range rest {
		if out.full {
			break // do not format arguments that cannot be shown
		}
		if i > 0 || len(rest) < len(args) {
			out.WriteByte(' ')
		}
		out.WriteString(w.consoleString(a))
	}
	return out.String()
}

func (w *Window) consoleString(v js.Value) string {
	if v.IsString() {
		return v.StringValue()
	}
	if o := v.Object(); o != nil {
		if n := w.nodeOf(v); n != nil {
			return w.describeNode(v)
		}
		if isErr, err := w.rt.Call(w.helper("tag"), js.Undefined, v); err == nil && isErr.StringValue() == "[object Error]" {
			if st, err := o.Get(w.rt, "stack"); err == nil && st.IsString() && st.StringValue() != "" {
				return st.StringValue()
			}
		}
	}
	return js.Inspect(w.rt, v)
}

func (w *Window) describeNode(v js.Value) string {
	n := w.nodeOf(v)
	if n == nil {
		return js.Inspect(w.rt, v)
	}
	s := w.serializeNode(n)
	if n.Type == 1 && len(s) > 200 {
		s = s[:200] + "…"
	}
	if n.Type == 9 {
		return "#document"
	}
	return s
}

func (w *Window) consoleEmit(level string, msg string) {
	if w.consoleState.indent > 0 {
		msg = clipConsole(msg, ConsoleMaxMessageBytes)
		pad := strings.Repeat("  ", min(w.consoleState.indent, consoleMaxIndent))
		msg = pad + strings.ReplaceAll(msg, "\n", "\n"+pad)
	}
	w.consoleOut(level, msg)
}

func (w *Window) installConsole() {
	con := w.rt.NewObject()
	// the console namespace's [[Prototype]] is an empty object inheriting
	// from Object.prototype (Console Standard, as in browsers)
	con.SetPrototype(w.rt.NewObject())
	cs := &w.consoleState
	cs.counts = map[string]int{}
	cs.timers = map[string]time.Time{}
	def := func(name string, fn Fn) {
		con.DefineDataProperty(name, w.Func(name, 0, fn).Value(), true, true, true)
	}
	logAt := func(level string) Fn {
		return func(c *Call) js.Value {
			w.consoleEmit(level, w.formatConsole(c.Args))
			return js.Undefined
		}
	}
	def("log", logAt("log"))
	def("info", logAt("info"))
	def("warn", logAt("warn"))
	def("error", logAt("error"))
	def("debug", logAt("debug"))
	def("dir", func(c *Call) js.Value {
		w.consoleEmit("log", js.Inspect(w.rt, c.Arg(0)))
		return js.Undefined
	})
	def("dirxml", logAt("log"))
	def("trace", func(c *Call) js.Value {
		msg := "Trace"
		if len(c.Args) > 0 {
			msg += ": " + w.formatConsole(c.Args)
		}
		if e, err := w.rt.RunScript("console.trace", "new Error().stack"); err == nil && e.IsString() {
			lines := strings.Split(e.StringValue(), "\n")
			if len(lines) > 1 {
				msg += "\n" + strings.Join(lines[1:], "\n")
			}
		}
		w.consoleEmit("debug", msg)
		return js.Undefined
	})
	def("assert", func(c *Call) js.Value {
		if c.Bool(0) {
			return js.Undefined
		}
		msg := "Assertion failed"
		if len(c.Args) > 1 {
			msg += ": " + w.formatConsole(c.Args[1:])
		}
		w.consoleEmit("error", msg)
		return js.Undefined
	})
	def("group", func(c *Call) js.Value {
		if len(c.Args) > 0 {
			w.consoleEmit("log", w.formatConsole(c.Args))
		}
		cs.indent++
		return js.Undefined
	})
	con.DefineDataProperty("groupCollapsed", w.get(con, "group"), true, true, true)
	def("groupEnd", func(c *Call) js.Value {
		if cs.indent > 0 {
			cs.indent--
		}
		return js.Undefined
	})
	label := func(c *Call) string { return c.StrOr(0, "default") }
	def("count", func(c *Call) js.Value {
		l := clipConsole(label(c), 1024)
		if _, ok := cs.counts[l]; !ok && len(cs.counts) >= consoleMaxLabels {
			return js.Undefined
		}
		cs.counts[l]++
		w.consoleEmit("info", fmt.Sprintf("%s: %d", l, cs.counts[l]))
		return js.Undefined
	})
	def("countReset", func(c *Call) js.Value { delete(cs.counts, label(c)); return js.Undefined })
	def("time", func(c *Call) js.Value {
		l := clipConsole(label(c), 1024)
		if _, ok := cs.timers[l]; ok {
			w.consoleEmit("warn", fmt.Sprintf("Timer '%s' already exists", l))
			return js.Undefined
		}
		if len(cs.timers) >= consoleMaxLabels {
			return js.Undefined
		}
		cs.timers[l] = w.host.Now()
		return js.Undefined
	})
	timeLog := func(end bool) Fn {
		return func(c *Call) js.Value {
			l := clipConsole(label(c), 1024)
			t0, ok := cs.timers[l]
			if !ok {
				w.consoleEmit("warn", fmt.Sprintf("Timer '%s' does not exist", l))
				return js.Undefined
			}
			ms := float64(w.host.Now().Sub(t0)) / float64(time.Millisecond)
			msg := fmt.Sprintf("%s: %s ms", l, strconv.FormatFloat(ms, 'f', 3, 64))
			if !end && len(c.Args) > 1 {
				msg += " " + w.formatConsole(c.Args[1:])
			}
			if end {
				delete(cs.timers, l)
				msg += " - timer ended"
			}
			w.consoleEmit("info", msg)
			return js.Undefined
		}
	}
	def("timeEnd", timeLog(true))
	def("timeLog", timeLog(false))
	def("timeStamp", func(c *Call) js.Value { return js.Undefined })
	def("profile", func(c *Call) js.Value { return js.Undefined })
	def("profileEnd", func(c *Call) js.Value { return js.Undefined })
	def("clear", func(c *Call) js.Value { return js.Undefined })
	def("table", func(c *Call) js.Value {
		w.consoleEmit("log", w.consoleTable(c, c.Arg(0)))
		return js.Undefined
	})
	w.consoleObj = con
	w.global.DefineDataProperty("console", con.Value(), true, false, true)
}

// consoleTable renders console.table as a text table.
func (w *Window) consoleTable(c *Call, data js.Value) string {
	o := data.Object()
	if o == nil {
		return w.consoleString(data)
	}
	keys, err := o.Keys(c.RT)
	if err != nil {
		return w.consoleString(data)
	}
	if len(keys) > 1000 {
		keys = keys[:1000]
	}
	cols := []string{}
	colSeen := map[string]bool{}
	hasValues := false
	type row struct {
		idx   string
		cells map[string]string
		value string
	}
	var rows []row
	for _, k := range keys {
		v, err := o.Get(c.RT, k)
		if err != nil {
			continue
		}
		r := row{idx: k, cells: map[string]string{}}
		if vo := v.Object(); vo != nil && !v.IsCallable() {
			ks, _ := vo.Keys(c.RT)
			for _, ck := range ks {
				if !colSeen[ck] && len(cols) >= 50 {
					continue // column cap
				}
				cv, err := vo.Get(c.RT, ck)
				if err != nil {
					continue
				}
				if !colSeen[ck] {
					colSeen[ck] = true
					cols = append(cols, ck)
				}
				if cv.IsString() {
					r.cells[ck] = clipConsole("'"+cv.StringValue()+"'", consoleMaxCell)
				} else {
					r.cells[ck] = clipConsole(js.Inspect(c.RT, cv), consoleMaxCell)
				}
			}
		} else {
			hasValues = true
			r.value = clipConsole(js.Inspect(c.RT, v), consoleMaxCell)
		}
		rows = append(rows, r)
	}
	header := append([]string{"(index)"}, cols...)
	if hasValues {
		header = append(header, "Value")
	}
	table := [][]string{header}
	for _, r := range rows {
		line := []string{r.idx}
		for _, col := range cols {
			line = append(line, r.cells[col])
		}
		if hasValues {
			line = append(line, r.value)
		}
		table = append(table, line)
	}
	widths := make([]int, len(header))
	for _, l := range table {
		for i, s := range l {
			if n := len([]rune(s)); n > widths[i] {
				widths[i] = n
			}
		}
	}
	var b strings.Builder
	sep := func(l, m, r string) {
		b.WriteString(l)
		for i, wd := range widths {
			if i > 0 {
				b.WriteString(m)
			}
			b.WriteString(strings.Repeat("─", wd+2))
		}
		b.WriteString(r + "\n")
	}
	sep("┌", "┬", "┐")
	for li, l := range table {
		b.WriteString("│")
		for i, s := range l {
			pad := widths[i] - len([]rune(s))
			b.WriteString(" " + strings.Repeat(" ", pad/2) + s + strings.Repeat(" ", pad-pad/2) + " │")
		}
		b.WriteString("\n")
		if li == 0 {
			sep("├", "┼", "┤")
		}
	}
	sep("└", "┴", "┘")
	return strings.TrimRight(b.String(), "\n")
}
