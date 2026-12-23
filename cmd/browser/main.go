// Command browser is the GUI web browser (X11) and a headless screenshot
// tool.
//
//	browser [URL]                                   open a window
//	browser -profile DIR [URL]                      use the profile in DIR
//	browser -private [URL]                          in-memory profile (nothing saved)
//	browser -headless -w 1280 -h 800 -o out.png [-wait 2s] [-full] URL
//	browser -headless -dump-dom URL
//	browser -text [URL]                             text-mode browser in the terminal (links/w3m style)
//	browser -dump [-cols 80] URL                    page as text with numbered links (lynx -dump)
//	browser -lang fr-FR,fr [URL]                    preferred languages
//	browser -mcp [-headed] [-profile DIR]           MCP server on stdio for AI agents (MCP.md)
//
// The GUI's navigator.languages / Accept-Language / Intl default locale
// follow the OS locale; headless and -text runs use en-US so their output
// does not depend on the machine ("-lang os" opts in).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"time"

	"browser/engine"
	"browser/html"
	"browser/internal/gctune"
	"browser/netload"
	"browser/platform"
	fakecapture "browser/platform/headless"
	"browser/profile"
	"browser/rtc"
	"browser/rtc/pc"
	"browser/ui"
)

func main() {
	gctune.Start(gctune.Config{}) // heap-goal floor + soft memory limit (internal/gctune)
	headless := flag.Bool("headless", false, "render without a window and write a screenshot")
	width := flag.Int("w", 1280, "viewport width (CSS px)")
	height := flag.Int("h", 800, "viewport height (CSS px)")
	out := flag.String("o", "", "output PNG file (headless)")
	wait := flag.Duration("wait", 0, "extra time to wait after load and idle (headless)")
	timeout := flag.Duration("timeout", 30*time.Second, "maximum time to wait for the page (headless)")
	full := flag.Bool("full", false, "capture the full page height (headless)")
	dumpDOM := flag.Bool("dump-dom", false, "print the serialized DOM after load (headless)")
	scripting := flag.Bool("js", true, "enable JavaScript")
	dpr := flag.Float64("dpr", 1, "device pixel ratio / zoom")
	search := flag.String("search", "internal", "address-bar search: internal (script-free about:search page built from DuckDuckGo results), ddg (plain DuckDuckGo HTML page), or a search URL prefix; default: the search engine chosen in about:settings")
	quiet := flag.Bool("q", false, "do not print console messages")
	dark := flag.Bool("dark", false, "forced dark reading mode (toggle in the GUI with Ctrl+Shift+D)")
	textMode := flag.Bool("text", false, "text-mode browser in the terminal (like links/w3m); prints the page like -dump when not on a terminal")
	textCols := flag.Int("cols", 80, "-dump width in cells (default: the terminal width, else 80)")
	profileDir := flag.String("profile", "", "profile directory (cookies, history, bookmarks, cache, localStorage); default "+defaultProfileHelp())
	private := flag.Bool("private", false, "private browsing: in-memory profile, nothing is written to disk")
	lang := flag.String("lang", "", "preferred languages as navigator.languages / Accept-Language, comma-separated (e.g. fr-FR,fr); \"os\" = the OS locale; default: the OS locale in the GUI, en-US headless")
	webrtc := flag.Bool("webrtc", false, "enable WebRTC (RTCPeerConnection) for this run regardless of the about:settings pref (secure contexts only)")
	// test-harness switches named as Chromium's
	fakeUI := flag.Bool("use-fake-ui-for-media-stream", false, "accept camera, microphone and screen prompts automatically (test harnesses; temporary profiles only: headless or -private)")
	fakeDevice := flag.Bool("use-fake-device-for-media-stream", false, "synthetic camera (test pattern), microphone (tone) and screen instead of the real devices")
	fakeVideo := flag.String("use-file-for-fake-video-capture", "", "the synthetic camera plays this .y4m (4:2:0) file (implies -use-fake-device-for-media-stream)")
	fakeAudio := flag.String("use-file-for-fake-audio-capture", "", "the synthetic microphone plays this .wav file (implies -use-fake-device-for-media-stream)")
	autoplayPolicy := flag.String("autoplay-policy", "", "\"no-user-gesture-required\" lets media and AudioContext start without a user gesture (test harnesses)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: browser [flags] [URL or file]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	target := strings.Join(flag.Args(), " ")
	gui := !*textMode && !*dumpMode && !*headless && *out == "" && !*dumpDOM && *printPDFOut == ""
	// The real network for peer connections; documents still see
	// RTCPeerConnection only while the WebRTC pref (or -webrtc) is on.
	engine.SetRTCNet(pc.SystemNet())
	if *webrtc {
		engine.SetRTCPrefsOverride(&rtc.Prefs{Enabled: true})
	}
	switch *autoplayPolicy {
	case "", "user-gesture-required", "document-user-activation-required":
	case "no-user-gesture-required":
		engine.SetAutoplayWithoutGesture(true)
	default:
		fmt.Fprintln(os.Stderr, "browser: unknown -autoplay-policy", *autoplayPolicy)
		os.Exit(2)
	}
	if *fakeDevice || *fakeVideo != "" || *fakeAudio != "" {
		if _, err := platform.UseFakeCapture(fakecapture.CaptureOptions{VideoFile: *fakeVideo, AudioFile: *fakeAudio}); err != nil {
			fmt.Fprintln(os.Stderr, "browser: fake capture devices:", err)
			os.Exit(2)
		}
	}
	if *fakeUI {
		// the engine applies it to in-memory profiles only; refuse it
		// outright for a profile on disk
		if !*private && !*headless && *out == "" && !*dumpDOM && *printPDFOut == "" {
			fmt.Fprintln(os.Stderr, "browser: -use-fake-ui-for-media-stream needs a temporary profile (-private or -headless)")
			os.Exit(2)
		}
		engine.SetFakeMediaUI(true)
	}
	netload.SetSystemLanguages(preferredLanguages(*lang, gui, platform.PreferredLanguages, netload.OSLanguages))

	if code, ok := runMCP(*profileDir, *width, *height, *dpr, *scripting, target); ok {
		os.Exit(code) // -mcp (mcp.go, MCP.md)
	}
	if code, ok := runTextModes(*textMode, target, *textCols, *timeout, *scripting, *quiet, *search, *profileDir, *private); ok {
		os.Exit(code) // -text, -dump (text.go)
	}
	if *headless || *out != "" || *dumpDOM || *printPDFOut != "" {
		if target == "" {
			flag.Usage()
			os.Exit(2)
		}
		forcedDark = *dark
		os.Exit(runHeadless(target, *width, *height, *dpr, *out, *wait, *timeout, *full, *dumpDOM, *scripting, *quiet, *search))
	}
	if gui && wantAutoText() {
		os.Exit(runTUI(target, *scripting, *search, *profileDir, *private)) // no display: text mode (text.go)
	}
	// an explicit -dpr overrides the display scale factor
	uiDPR := 0.0
	uiSearch := "" // the profile's search engine setting unless -search is given
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dpr":
			uiDPR = *dpr
		case "search":
			uiSearch = *search
		}
	})
	prof := openProfile(*profileDir, *private)
	cfg := ui.Config{
		Width: *width, Height: *height, DPR: uiDPR, Scripting: *scripting, SearchURL: uiSearch,
		Home: target, Quiet: *quiet, ForcedDark: *dark, Profile: prof, Private: *private,
	}
	var runErr error
	platform.RunMain(func() { runErr = ui.Run(cfg) })
	if err := prof.Close(); err != nil {
		fmt.Fprintln(os.Stderr, "browser: saving profile:", err)
	}
	if runErr != nil {
		fmt.Fprintln(os.Stderr, "browser:", runErr)
		os.Exit(1)
	}
}

// preferredLanguages resolves the -lang flag: an explicit list as given;
// "os" (or no flag in the GUI) the OS locale, preferring the platform's
// preferred-language list (macOS) over the locale environment; otherwise
// en-US, so that headless output is reproducible.
func preferredLanguages(flagVal string, gui bool, platformLangs, osLangs func() []string) []string {
	flagVal = strings.TrimSpace(flagVal)
	if flagVal == "os" || (flagVal == "" && gui) {
		if l := platformLangs(); len(l) > 0 {
			return netload.ExpandLanguages(l)
		}
		return osLangs()
	}
	if flagVal != "" {
		return strings.Split(flagVal, ",")
	}
	return []string{"en-US", "en"}
}

// defaultProfileHelp names the default profile location for -help.
func defaultProfileHelp() string {
	d, err := profile.DefaultDir()
	if err != nil {
		return "in the OS's application data folder"
	}
	if c, err := profile.DefaultCacheDir(); err == nil {
		return d + " (disk cache in " + c + ")"
	}
	return d
}

// keep main() on the main OS thread (AppKit requirement on macOS)
func init() { runtime.LockOSThread() }

// openProfile opens the GUI's profile (also -text's): in memory for
// -private, else the directory (default profile.DefaultDir()). If another
// instance holds the profile, or it cannot be opened, the browser runs
// with an in-memory profile and says so. Scripts are blocked by default
// for a person browsing (unless the user chose otherwise in
// about:settings): sites are allowed from the toolbar's JavaScript
// button. -mcp, -headless, -dump and the developer tools keep scripts on.
func openProfile(dir string, private bool) *profile.Profile {
	p := openProfileDir(dir, private)
	p.Prefs().SetJavaScriptDefault(false)
	return p
}

func openProfileDir(dir string, private bool) *profile.Profile {
	// in-memory profiles start with the regular profile's settings
	// (search engine, appearance, site settings); changes are not saved
	inMemory := func() *profile.Profile { return profile.OpenInMemoryWithPrefs(profile.ReadPrefs(dir)) }
	if private {
		return profile.OpenPrivate(profile.ReadPrefs(dir))
	}
	prof, err := profile.Open(profile.Options{Dir: dir})
	if err == nil {
		return prof
	}
	if errors.Is(err, profile.ErrLocked) {
		fmt.Fprintln(os.Stderr, "browser: the profile is in use by another browser instance; using a temporary in-memory profile (nothing will be saved)")
	} else {
		fmt.Fprintln(os.Stderr, "browser: cannot open profile:", err, "- using a temporary in-memory profile")
	}
	return inMemory()
}

// forcedDark is the -dark flag for headless mode.
var forcedDark bool

func runHeadless(target string, w, h int, dpr float64, out string, wait, timeout time.Duration, full, dumpDOM, scripting, quiet bool, search string) int {
	u := ui.ResolveInput(context.Background(), target, search, nil, time.Second)
	loader := netload.NewLoader()
	cfg := engine.Config{
		Width: int(float64(w) * dpr), Height: int(float64(h) * dpr), DPR: dpr,
		Loader: loader, ScriptingEnabled: scripting, ForcedDark: forcedDark,
		OnConsole: func(level, msg string) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "console.%s: %s\n", level, engine.TerminalSafe(msg))
			}
		},
	}
	p := engine.NewPage(cfg)
	defer closeBounded(p)
	p.Navigate(u)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	go func() {
		select {
		case <-sig:
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := p.WaitIdle(ctx); err != nil {
		fmt.Fprintln(os.Stderr, "browser: page did not finish loading:", err)
	}
	if wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}
	}
	if ctx.Err() != nil {
		// -timeout (or ^C): stop the page even if a task is stuck (a
		// long script, a huge restyle), then render what is there
		p.Abandon()
	}
	code := 0
	if *printPDFOut != "" {
		code = writePrintPDF(p)
	}
	if dumpDOM {
		var s string
		dctx, dcancel := context.WithTimeout(context.Background(), 10*time.Second)
		p.Do(dctx, func(d *engine.Doc) {
			if doc := d.Document(); doc != nil {
				s = html.Serialize(&doc.Node)
			}
		})
		dcancel()
		fmt.Println(stdoutSafe(s))
	}
	if out != "" {
		var err error
		img, err := snapshotBounded(p, full, 10*time.Second)
		if err != nil {
			fmt.Fprintln(os.Stderr, "browser: screenshot failed:", err)
			return 1
		}
		f, err := os.Create(out)
		if err != nil {
			fmt.Fprintln(os.Stderr, "browser:", err)
			return 1
		}
		if err := png.Encode(f, img); err != nil {
			fmt.Fprintln(os.Stderr, "browser:", err)
			code = 1
		}
		if err := f.Close(); err != nil {
			code = 1
		}
	}
	return code
}

// closeBounded closes p, giving up after a few seconds: the event loop
// can be stuck in host work that does not poll for interrupts, and the
// process must still exit (-timeout).
func closeBounded(p *engine.Page) {
	done := make(chan struct{})
	go func() {
		p.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		fmt.Fprintln(os.Stderr, "browser: page did not shut down; exiting anyway")
	}
}

// snapshotBounded is p.Snapshot giving up after d.
func snapshotBounded(p *engine.Page, full bool, d time.Duration) (*image.RGBA, error) {
	type res struct {
		img *image.RGBA
		err error
	}
	ch := make(chan res, 1)
	go func() {
		img, err := p.Snapshot(full)
		ch <- res{img, err}
	}()
	select {
	case r := <-ch:
		return r.img, r.err
	case <-time.After(d):
		return nil, context.DeadlineExceeded
	}
}
