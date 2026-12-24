package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"browser/engine"
	"browser/layout"
	"browser/netload"
	"browser/platform/term"
	"browser/profile"
	"browser/textgrid"
	"browser/tui"
	"browser/tui/vt"
	"browser/ui"
)

// Text mode flags (see also -text and -cols in main.go).
var (
	dumpMode    = flag.Bool("dump", false, "print the rendered page as text with a numbered link list (like lynx -dump) and exit; exit status 1 when the page failed to load (DNS, connection, TLS, blocked, warning page: its text is still printed), 0 otherwise (HTTP errors included)")
	textImages  = flag.Bool("images", false, "text mode: load images (shown as pixels where the terminal supports it) instead of their [alt] text")
	imageProto  = flag.String("image-proto", "auto", "text mode inline images: auto (detect), kitty, iterm2, sixel or none")
	textBidi    = flag.String("text-bidi", "auto", "text mode right-to-left text: visual (the terminal does not reorder), logical (it does: Terminal.app, Konsole) or auto (-dump: logical order for files and pipes)")
	noNumbers   = flag.Bool("nonumbers", false, "-dump: no [n] link markers and no reference list")
	textColors  = flag.String("colors", "auto", "text mode colors: auto, truecolor, 256, 16 or mono")
	pageColors  = flag.Bool("page-colors", false, "text mode: show the page's own colors (toggle with c)")
	dumpTimeout = flag.Duration("dump-wait", 0, "-dump: extra time to wait after load")
	consoleLog  = flag.String("console-log", "", "text mode: append the pages' console errors and warnings to this file")
)

// runTextModes runs -dump and -text. ok is false when neither applies.
// -text is interactive when stdin and stdout are terminals and behaves
// like -dump otherwise.
func runTextModes(text bool, target string, cols int, timeout time.Duration, scripting, quiet bool, search, profileDir string, private bool) (code int, ok bool) {
	if !text && !*dumpMode {
		return 0, false
	}
	if text && !*dumpMode && term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) {
		return runTUI(target, scripting, search, profileDir, private), true
	}
	if target == "" {
		flag.Usage()
		return 2, true
	}
	if !isFlagSet("cols") && term.IsTerminal(os.Stdout.Fd()) {
		if t, err := term.Open(); err == nil {
			if c, _, err := t.Size(); err == nil && c > 10 {
				cols = c
			}
			t.Close()
		}
	} else if !isFlagSet("cols") {
		cols = 80
	}
	dumpProfileDir = profileDir
	if private {
		profileDir = "" // -private: a temporary profile, the settings still read from DIR
	}
	prof, err := openRunProfile(profileDir) // -profile DIR: used fully (profilerun.go)
	if err != nil {
		warn(err)
		return 1, true
	}
	dumpProfile = prof
	stop := closeOnSignal(prof)
	code = runDump(target, cols, timeout, scripting, quiet, search)
	stop()
	closeRunProfile(prof) // runDump closed its page
	return code, true
}

// dumpProfile is the -profile DIR profile of -dump (nil: none, the page
// keeps its storage in memory).
var dumpProfile *profile.Profile

func isFlagSet(name string) bool {
	set := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
}

// boolFlag returns the value of a boolean command-line flag.
func boolFlag(name string) bool {
	f := flag.Lookup(name)
	return f != nil && f.Value.String() == "true"
}

// wantAutoText reports whether the GUI should fall back to the TUI: no
// display server to talk to and a terminal on stdin and stdout.
func wantAutoText() bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" || runtime.GOOS == "android" || runtime.GOOS == "ios" {
		return false
	}
	if os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != "" {
		return false
	}
	return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd())
}

// runTUI runs the interactive text browser.
func runTUI(target string, scripting bool, search, profileDir string, private bool) int {
	uiSearch := ""
	if isFlagSet("search") {
		uiSearch = search
	}
	var clog *os.File
	if *consoleLog != "" {
		f, err := os.OpenFile(*consoleLog, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
		if err != nil {
			warn("console log:", err)
			return 1
		}
		clog = f
		defer clog.Close()
	}
	private = private || alwaysPrivate(profileDir) // "Always open private windows": as with -private (main.go)
	askOnLock = true                               // a profile in use: ask on the terminal (askLockedProfile)
	prof := openProfile(profileDir, private)
	textModeStart = true
	applyPersonPosture(prof, profileDir, private, boolFlag("no-first-run")) // posture.go: Strict for a new profile
	// the UI language: -ui-lang, the profile's setting or the OS (uilang.go)
	initUILanguage(prof, true)
	tcfg := tui.Config{
		Home: target, Profile: prof, Private: private, Scripting: scripting, SearchURL: uiSearch,
		Images: *textImages, ImageProto: *imageProto, Reader: *readerDump, Bidi: *textBidi, Colors: *textColors, PageColors: *pageColors,
	}
	if clog != nil {
		tcfg.ConsoleLog = clog
	}
	l, stopBlock := tuiLoader(prof) // blocker.go
	defer stopBlock()
	if l != nil {
		tcfg.Loader = l
	}
	err := tui.Run(tcfg)
	if cerr := prof.Close(); cerr != nil {
		warn("saving profile:", cerr)
	}
	var sigErr *tui.SignalError
	if errors.As(err, &sigErr) {
		// interrupted or killed: the conventional status, no message
		if n, ok := sigErr.Sig.(syscall.Signal); ok {
			return 128 + int(n)
		}
		return 1
	}
	if err != nil {
		warn(err)
		return 1
	}
	return 0
}

// askOnLock makes openProfile ask what to do when the profile is still
// in use after the wait (askLockedProfile): set by the interactive text
// mode, which owns the terminal. The GUI starts a private session and
// says so (main.go).
var askOnLock bool

// askLockedProfile asks on the terminal whether to retry opening the
// profile held by another instance (true), start a temporary private
// session (false) or quit (exits).
func askLockedProfile(dir string) bool {
	if !term.IsTerminal(os.Stdin.Fd()) {
		return false
	}
	name := dir
	if name == "" {
		name = "your profile"
	}
	for i := 0; i < 100; i++ {
		fmt.Fprintf(stderr(), "%s is in use by another browser instance.\n[r] retry  [t] temporary private session (nothing saved)  [q] quit: ", engine.TerminalSafe(name))
		var line string
		if _, err := fmt.Fscanln(os.Stdin, &line); errors.Is(err, io.EOF) {
			return false // end of input: the temporary session
		}
		switch strings.ToLower(strings.TrimSpace(line)) {
		case "r", "retry":
			return true
		case "t", "temporary":
			return false
		case "q", "quit":
			os.Exit(1)
		}
	}
	return false
}

// dumpProfileDir is -profile for runDump's content blocker.
var dumpProfileDir string

// runDump loads target and prints it as text (textgrid.Grid.Dump): the
// page laid out in cells, cols wide, links numbered. timeout bounds the
// whole run (loading, settling, reader view), plus a short grace to
// render what is there.
func runDump(target string, cols int, timeout time.Duration, scripting, quiet bool, search string) int {
	cols = max(10, min(cols, textgrid.MaxCols))
	layout.ScrollbarSize = 0 // no gutter eating grid columns
	deadline := time.Now().Add(timeout)
	u := ui.ResolveInput(context.Background(), target, search, nil, time.Second)
	var loader *netload.Loader
	if dumpProfile != nil {
		loader = dumpProfile.NewLoader() // the profile's cookies, cache, HSTS and network settings
	}
	if bl := dumpBlocker(dumpProfileDir); bl != nil { // blocker.go
		if loader == nil {
			loader = netload.NewLoader()
		}
		loader.Blocker = bl
	}
	p := engine.NewPage(engine.Config{
		Loader: loader, Profile: dumpProfile,
		Width: int(float64(cols) * textgrid.CellW), Height: 50 * int(textgrid.CellH), DPR: 1,
		ScriptingEnabled: scripting, PrefersDark: headlessPrefersDark(dumpProfile), Fonts: engine.TextFonts(), TextMode: true, TextImages: *textImages,
		OnConsole: func(level, msg string) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "console.%s: %s\n", level, engine.TerminalSafe(msg))
			}
		},
	})
	defer closeBounded(p)
	p.Navigate(u)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	timedOut := false
	if err := p.WaitIdle(ctx); err != nil {
		timedOut = true
	} else {
		timedOut = dumpSettle(ctx, p, *dumpTimeout) != nil
	}
	if timedOut && !*readerDump {
		warn("page did not finish loading:", context.DeadlineExceeded)
		p.Abandon() // render what is there, even if a task is stuck
	}
	// rendering after the deadline: a short grace
	grace := func() (context.Context, context.CancelFunc) {
		return context.WithDeadline(context.Background(), maxTime(deadline, time.Now()).Add(dumpGrace))
	}
	if *readerDump {
		if timedOut {
			warn("page did not finish loading:", context.DeadlineExceeded)
			// stop loading but keep the page running: the reader view is
			// a new document (Abandon would freeze it)
			p.Stop()
			p.StopScript()
		}
		rctx, rcancel := grace()
		code, done := dumpReader(rctx, p)
		rcancel()
		if done {
			return code
		}
	}
	var g *textgrid.Grid
	var info engine.AgentInfo
	dctx, dcancel := grace()
	defer dcancel()
	// as wide as the content (wide tables, pre): long lines rather than lost text
	if !p.Do(dctx, func(d *engine.Doc) { g, info = d.TextGridWith(textgrid.Options{Wide: true}), d.AgentInfo() }) || g == nil {
		warn("text rendering failed")
		return 1
	}
	status := dumpStatus(info)
	if timedOut && strings.TrimSpace(g.Dump(textgrid.DumpOptions{NoNumbers: true, NoReferences: true})) == "" {
		status = 1 // nothing to show before the deadline
	}
	if strings.EqualFold(*outFormat, "json") { // dumpjson.go
		d := buildDumpJSON(g, info, *noNumbers)
		dumpJSONLogical(&d, g)
		b, err := marshalDumpJSON(d)
		if err != nil {
			warn(err)
			return 1
		}
		os.Stdout.Write(jsonStdoutSafe(b)) // (encoding/json escapes C0 only)
		return status
	}
	fmt.Print(dumpBidi(stdoutSafe(g.Dump(textgrid.DumpOptions{NoNumbers: *noNumbers}))))
	return status
}

// dumpGrace is the time -dump gives itself past -timeout to render and
// print what the page has.
const dumpGrace = 5 * time.Second

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// Settling of -dump (dumpSettle).
const (
	settlePoll  = 100 * time.Millisecond
	settleQuiet = 400 * time.Millisecond // unchanged this long: settled
	settleBusy  = 3 * time.Second        // still changing after this long: printed anyway
	settleBlank = 15 * time.Second       // an empty document waits this long for its timers
	// an empty document without timers waits this long
	settleBlankIdle = 5 * time.Second
)

// dumpSettle waits, once the page first went idle, for what its scripts
// do right after load: a navigation they start (a redirect, a reload
// after a challenge page) is waited for, content that keeps arriving (an
// app mounting) until it stops changing and the network is quiet
// (settleQuiet, at most settleBusy), an empty document a while longer (settleBlankIdle, or
// settleBlank while it has timers). extra is -dump-wait, waited first.
// It returns ctx's error when the deadline came first.
func dumpSettle(ctx context.Context, p *engine.Page, extra time.Duration) error {
	if extra > 0 {
		sleepCtx(ctx, min(extra, time.Minute))
	}
	start, stable := time.Now(), time.Now()
	var last engine.TextSettle
	have := false
	for i := 0; i < 100000; i++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		var s engine.TextSettle
		if !p.Do(ctx, func(d *engine.Doc) { s = d.TextSettle() }) {
			return ctx.Err()
		}
		if s.Navigating {
			// the next document is on its way: wait for its load event
			// (not for idle: it may poll the network forever)
			start, stable, have = time.Now(), time.Now(), false
			sleepCtx(ctx, settlePoll)
			continue
		}
		if !have || s.URL != last.URL || s.Fetching || settleChanged(last.Text, s.Text) {
			stable = time.Now()
		}
		last, have = s, true
		el := time.Since(start)
		quiet := time.Since(stable) >= settleQuiet
		if s.Text == 0 {
			// an empty document (a script yet to build the page, a
			// challenge page about to reload): longer while it has timers
			limit := settleBlankIdle
			if s.Timer >= 0 && s.Timer < settleBlank-el {
				limit = settleBlank
			}
			if quiet && el >= limit {
				return nil
			}
		} else if quiet || el >= settleBusy {
			return nil
		}
		sleepCtx(ctx, settlePoll)
	}
	return nil
}

// settleChanged reports a change of the text count (settleText) that is
// more than a ticker or a clock moving.
func settleChanged(a, b int) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d > max(32, a/20)
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// dumpStatus is -dump's exit status: 1 when the main document failed to
// load and the browser's error or warning page was dumped instead (DNS,
// connection, TLS, blocked, HTTPS-Only, threat warning), 0 for a page
// the server sent, HTTP error pages included.
func dumpStatus(info engine.AgentInfo) int {
	if info.ErrorPage {
		return 1
	}
	return 0
}

// dumpBidi puts lines with right-to-left text in logical order (the
// order of the text: files, pipes, editors, grep) unless the output is a
// terminal that does not reorder lines (-text-bidi; auto: detected for a
// terminal, logical for files and pipes). Visual lines sent to a
// terminal are wrapped in ECMA-48 BDSM explicit mode, so that one that
// implements bidi (VTE, mintty) leaves them as they are.
func dumpBidi(s string) string {
	tty := false
	if st, err := os.Stdout.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		tty = true
	}
	return dumpBidiFor(s, *textBidi, tty, os.Getenv)
}

func dumpBidiFor(s, flagVal string, tty bool, getenv func(string) string) string {
	m, auto, ok := vt.ParseBidiMode(flagVal)
	if !ok {
		m, auto = vt.BidiVisual, true
	}
	if auto {
		m = vt.BidiLogical
		if tty {
			m = vt.DetectBidi(getenv)
		}
	}
	if !hasRTL(s) {
		return s
	}
	if m != vt.BidiLogical {
		if tty {
			return "\x1b[8l" + s + "\x1b[8h"
		}
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = vt.LogicalLine(l)
	}
	return strings.Join(lines, "\n")
}

// hasRTL reports a right-to-left letter (Hebrew, Arabic, Syriac, Thaana,
// N'Ko and their presentation forms) in s.
func hasRTL(s string) bool {
	for _, r := range s {
		if r >= 0x590 && r <= 0x8ff || r >= 0xfb1d && r <= 0xfdff || r >= 0xfe70 && r <= 0xfeff ||
			r >= 0x10800 && r <= 0x10fff || r >= 0x1e800 && r <= 0x1efff {
			return true
		}
	}
	return false
}

// dumpJSONLogical puts the text of a -format=json dump in logical order:
// the page's text and the texts of links and buttons read from its cells
// (a text that is not in its cells, such as an accessible label, is
// already in logical order).
func dumpJSONLogical(d *dumpJSON, g *textgrid.Grid) {
	if !hasRTL(d.Text) {
		return
	}
	d.Text = dumpBidiFor(d.Text, "logical", false, nil)
	li, ci := 0, 0
	for i := range g.Elems {
		e := &g.Elems[i]
		var p *string
		if e.Kind == textgrid.ElemLink {
			if li < len(d.Links) {
				p = &d.Links[li].Text
			}
			li++
		} else {
			if ci < len(d.Controls) && d.Controls[ci].Label == e.Text {
				p = &d.Controls[ci].Label
			}
			ci++
		}
		if p == nil || !hasRTL(*p) || !inCells(g, e, *p) {
			continue
		}
		*p = vt.LogicalLine(*p)
	}
}

// inCells reports whether s is in the rows that element e covers (in
// visual order: read from its cells).
func inCells(g *textgrid.Grid, e *textgrid.Elem, s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return false
	}
	for k, rr := range e.Rects {
		if k >= 8 {
			break
		}
		for row := max(0, rr.R0); row < min(rr.R1, g.Rows) && row < rr.R0+16; row++ {
			if strings.Contains(g.RowText(row), s) {
				return true
			}
		}
	}
	return false
}

// jsonStdoutSafe makes JSON terminal-safe when stdout is a terminal:
// DEL, C1 controls and format characters (bidi overrides, zero-width
// characters, U+2028/9), and every non-ASCII character in a non-UTF-8
// locale (whose terminal takes UTF-8 continuation bytes for C1 codes),
// become \uXXXX escapes. Such characters only occur inside JSON strings,
// so the result is the same JSON value.
func jsonStdoutSafe(b []byte) []byte {
	if st, err := os.Stdout.Stat(); err != nil || st.Mode()&os.ModeCharDevice == 0 {
		return b
	}
	return jsonTerminalSafe(b, runtime.GOOS != "windows" && !engine.TerminalUTF8(os.Getenv))
}

func jsonTerminalSafe(b []byte, ascii bool) []byte {
	out := make([]byte, 0, len(b)+len(b)/8)
	for i := 0; i < len(b); {
		r, n := utf8.DecodeRune(b[i:])
		switch {
		case r == utf8.RuneError && n <= 1:
			out = append(out, `\ufffd`...)
		case r == 0x7f || r >= 0x80 && r <= 0x9f || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) || ascii && r >= 0x80:
			if r > 0xffff {
				hi, lo := utf16.EncodeRune(r)
				out = fmt.Appendf(out, `\u%04x\u%04x`, hi, lo)
			} else {
				out = fmt.Appendf(out, `\u%04x`, r)
			}
		default:
			out = append(out, b[i:i+n]...)
		}
		i += n
	}
	return out
}

// stdoutSafe escapes terminal control characters in page-derived output
// when stdout is a terminal (pipes and files get the bytes unchanged).
func stdoutSafe(s string) string {
	if st, err := os.Stdout.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		return engine.TerminalSafe(s)
	}
	return s
}
