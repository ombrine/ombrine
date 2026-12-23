package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"runtime"
	"time"

	"browser/engine"
	"browser/layout"
	"browser/platform/term"
	"browser/textgrid"
	"browser/tui"
	"browser/ui"
)

// Text mode flags (see also -text and -cols in main.go).
var (
	dumpMode    = flag.Bool("dump", false, "print the rendered page as text with a numbered link list (like lynx -dump) and exit")
	textImages  = flag.Bool("images", false, "text mode: load images (shown as pixels where the terminal supports it) instead of their [alt] text")
	noNumbers   = flag.Bool("nonumbers", false, "-dump: no [n] link markers and no reference list")
	textColors  = flag.String("colors", "auto", "text mode colours: auto, truecolor, 256, 16 or mono")
	pageColors  = flag.Bool("page-colors", false, "text mode: show the page's own colours (toggle with c)")
	dumpTimeout = flag.Duration("dump-wait", 0, "-dump: extra time to wait after load")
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
	return runDump(target, cols, timeout, scripting, quiet, search), true
}

func isFlagSet(name string) bool {
	set := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			set = true
		}
	})
	return set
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
	prof := openProfile(profileDir, private)
	err := tui.Run(tui.Config{
		Home: target, Profile: prof, Private: private, Scripting: scripting, SearchURL: uiSearch,
		Images: *textImages, Colors: *textColors, PageColors: *pageColors,
	})
	if cerr := prof.Close(); cerr != nil {
		fmt.Fprintln(os.Stderr, "browser: saving profile:", cerr)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "browser:", err)
		return 1
	}
	return 0
}

// runDump loads target and prints it as text (textgrid.Grid.Dump): the
// page laid out in cells, cols wide, links numbered.
func runDump(target string, cols int, timeout time.Duration, scripting, quiet bool, search string) int {
	cols = max(10, min(cols, textgrid.MaxCols))
	layout.ScrollbarSize = 0 // no gutter eating grid columns
	u := ui.ResolveInput(context.Background(), target, search, nil, time.Second)
	p := engine.NewPage(engine.Config{
		Width: int(float64(cols) * textgrid.CellW), Height: 50 * int(textgrid.CellH), DPR: 1,
		ScriptingEnabled: scripting, Fonts: engine.TextFonts(), TextMode: true, TextImages: *textImages,
		OnConsole: func(level, msg string) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "console.%s: %s\n", level, engine.TerminalSafe(msg))
			}
		},
	})
	defer closeBounded(p)
	p.Navigate(u)
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "browser: page did not finish loading:", err)
		p.Abandon() // render what is there, even if a task is stuck
	}
	if *dumpTimeout > 0 {
		time.Sleep(min(*dumpTimeout, time.Minute))
	}
	var g *textgrid.Grid
	dctx, dcancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer dcancel()
	if !p.Do(dctx, func(d *engine.Doc) { g = d.TextGrid() }) || g == nil {
		fmt.Fprintln(os.Stderr, "browser: text rendering failed")
		return 1
	}
	fmt.Print(stdoutSafe(g.Dump(textgrid.DumpOptions{NoNumbers: *noNumbers})))
	return 0
}

// stdoutSafe escapes terminal control characters in page-derived output
// when stdout is a terminal (pipes and files get the bytes unchanged).
func stdoutSafe(s string) string {
	if st, err := os.Stdout.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 {
		return engine.TerminalSafe(s)
	}
	return s
}
