// Command browser is the GUI web browser (X11) and a headless screenshot
// tool.
//
//	browser [URL]                                   open a window
//	browser -profile DIR [URL]                      use the profile in DIR
//	browser -private [URL]                          in-memory profile (nothing saved)
//	browser -headless -w 1280 -h 800 -o out.png [-wait 2s] [-full] URL
//	browser -headless -dump-dom URL
//	browser -headless -profile DIR -o out.png URL   headless with the profile's cookies and site storage (docs/command-line.md)
//	browser -text [URL]                             text-mode browser in the terminal (links/w3m style)
//	browser -dump [-cols 80] URL                    page as text with numbered links (lynx -dump)
//	browser -dump -reader [-markdown] URL           the page's article only (reader view), as text or Markdown
//	browser -lang fr-FR,fr [URL]                    preferred languages
//	browser -mcp [-headed] [-profile DIR]           MCP server on stdio for AI agents (docs/mcp.md)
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
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/html"
	"browser/internal/brand"
	"browser/internal/gctune"
	"browser/netload"
	"browser/platform"
	gpuhelper "browser/platform/gpu/helper"
	_ "browser/platform/gpu/helper/glesbackend" // the GPU server for the helper role (purego, helper only)
	fakecapture "browser/platform/headless"
	"browser/profile"
	"browser/rtc/pc"
	"browser/ui"
)

func main() {
	// The sandboxed GPU helper role (exact argv and fd layout set up by
	// platform/gpu/client); it never returns into the browser.
	if gpuhelper.IsHelperInvocation() {
		gpuhelper.Main()
		return
	}
	gctune.Start(gctune.Config{}) // heap-goal floor + soft memory limit (internal/gctune)
	headless := flag.Bool("headless", false, "render without a window; needs an output: -o FILE.png, -dump, -dump-dom, -save-page FILE, -print-to-pdf FILE or -mcp")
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
	dark := flag.Bool("dark", false, "force dark on pages (toggle in the GUI with Ctrl+Shift+D)")
	textMode := flag.Bool("text", false, "text-mode browser in the terminal (like links/w3m); prints the page like -dump when not on a terminal")
	textCols := flag.Int("cols", 80, "-dump width in cells (default: the terminal width, else 80)")
	profileDir := flag.String("profile", "", "profile directory (cookies, history, bookmarks, cache, localStorage); default "+defaultProfileHelp())
	private := flag.Bool("private", false, "private browsing: in-memory profile, nothing is written to disk; starts with the profile's settings, or in the Strict privacy posture when no profile was set up yet")
	lang := flag.String("lang", "", "preferred languages as navigator.languages / Accept-Language, comma-separated (e.g. fr-FR,fr); \"os\" = the OS locale; default: the OS locale in the GUI, en-US headless")
	uiLangFlag = flag.String("ui-lang", "", "language of the browser's own interface for this run: en, fr, es, de, it, pt-BR, ru, ja, ko, zh-CN, qps (pseudo-locale) or auto; default: the about:settings choice, else the OS language (pages follow -lang)")
	webrtc := flag.Bool("webrtc", false, "turn WebRTC (RTCPeerConnection, camera and microphone access) on for this run even if the about:settings switch is off (WebRTC is on by default)")
	noWebRTC := flag.Bool("no-webrtc", false, "turn WebRTC (RTCPeerConnection, camera and microphone access) off for this run")
	// test-harness switches named as Chromium's
	fakeUI := flag.Bool("use-fake-ui-for-media-stream", false, "accept camera, microphone and screen prompts automatically (test harnesses; temporary profiles only: -private, or -headless or -mcp without -profile)")
	fakeDevice := flag.Bool("use-fake-device-for-media-stream", false, "synthetic camera (test pattern), microphone (tone) and screen instead of the real devices")
	fakeVideo := flag.String("use-file-for-fake-video-capture", "", "the synthetic camera plays this .y4m (4:2:0) file (implies -use-fake-device-for-media-stream)")
	fakeAudio := flag.String("use-file-for-fake-audio-capture", "", "the synthetic microphone plays this .wav file (implies -use-fake-device-for-media-stream)")
	noFirstRun := flag.Bool("no-first-run", false, "do not open the welcome page on a new profile's first run and keep the plain default settings instead of the Strict posture (scripted GUI sessions; -headless, -dump and -mcp always keep the plain defaults)")
	autoplayPolicy := flag.String("autoplay-policy", "", "\"no-user-gesture-required\" lets media and AudioContext start without a user gesture (test harnesses); \"user-gesture-required\" applies Chromium's policy instead of the Autoplay setting")
	extraCA := flag.String("extra-ca", "", "PEM file of extra certificate authorities to trust for this run (home lab, intranet, test servers), added to the system roots")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: %s [flags] [URL or file]\n", brand.Program)
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nexit status: 0 success; 1 failure (with -dump: the page failed to load, its error page is still printed); 2 bad flags; 128+N ended by signal N (-text)\n")
	}
	flag.Parse()
	if *extraCA != "" {
		if err := loadExtraCA(*extraCA); err != nil {
			warn("-extra-ca:", err)
			os.Exit(2)
		}
	}
	target := strings.Join(flag.Args(), " ")
	gui := !*textMode && !*dumpMode && !*headless && *out == "" && !*dumpDOM && *printPDFOut == "" && !headlessSave()
	// The real network for peer connections; documents see
	// RTCPeerConnection while the WebRTC switch is on (the default),
	// unless -no-webrtc; -webrtc forces it on.
	engine.SetRTCNet(secureRTCNet(pc.SystemNet())) // securenet.go: STUN/TURN names via secure DNS
	if *webrtc && *noWebRTC {
		warn("-webrtc and -no-webrtc together")
		os.Exit(2)
	}
	if *webrtc || *noWebRTC {
		on := *webrtc
		engine.SetRTCEnabledOverride(&on)
	}
	if err := applyStrictEgress(*strictEgressFlag, *webrtc, *mcpAllowFile); err != nil { // strictegress.go
		warn(err)
		os.Exit(2)
	}
	switch *autoplayPolicy {
	case "":
		if !gui && !*textMode || *mcpMode {
			// headless output and -mcp keep Chromium's autoplay policy, not
			// the profile's Autoplay setting (engine/autoplay.go)
			engine.ForceAutoplayMode(engine.AutoplayStandard)
		}
	case "user-gesture-required", "document-user-activation-required":
		engine.ForceAutoplayMode(engine.AutoplayStandard)
	case "no-user-gesture-required":
		engine.SetAutoplayWithoutGesture(true)
	default:
		warn("unknown -autoplay-policy", *autoplayPolicy)
		os.Exit(2)
	}
	if *fakeDevice || *fakeVideo != "" || *fakeAudio != "" {
		if _, err := platform.UseFakeCapture(fakecapture.CaptureOptions{VideoFile: *fakeVideo, AudioFile: *fakeAudio}); err != nil {
			warn("fake capture devices:", err)
			os.Exit(2)
		}
	}
	if *fakeUI {
		// the engine applies it to in-memory profiles only; refuse it
		// outright for a profile on disk
		oneShot := *headless || *out != "" || *dumpDOM || *printPDFOut != "" || *mcpMode
		if !*private && !(oneShot && *profileDir == "") { // with -profile these modes use it (profilerun.go)
			warn("-use-fake-ui-for-media-stream needs a temporary profile (-private, or -headless or -mcp without -profile)")
			os.Exit(2)
		}
		engine.SetFakeMediaUI(true)
	}
	netload.SetSystemLanguages(preferredLanguages(*lang, gui, platform.PreferredLanguages, netload.OSLanguages))
	if *uiLangFlag != "" {
		initUILanguage(nil, false) // headless, -dump, -mcp: English unless -ui-lang (uilang.go)
	}

	// hardware video answers stay the same for the whole session (hwcaps.go);
	// temporary and private sessions read the snapshot but do not save it
	fixHWVideoCaps(*profileDir, !*private && (gui || *profileDir != ""))
	if code, ok := runMCP(*profileDir, *width, *height, *dpr, *scripting, target); ok {
		os.Exit(code) // -mcp (mcp.go, docs/mcp.md)
	}
	// the one-shot modes use -profile DIR fully, or a temporary
	// in-memory profile without it (profilerun.go)
	runProfile := *profileDir
	if *private {
		runProfile = ""
	}
	if headlessSave() && target != "" { // -save-page, -dump -format=mhtml|pdf|html (savepage.go)
		forcedDark = *dark
		os.Exit(runHeadlessProfile(runProfile, target, *width, *height, *dpr, *out, *wait, *timeout, *full, *dumpDOM, *scripting, *quiet, *search))
	}
	if code, ok := runTextModes(*textMode, target, *textCols, *timeout, *scripting, *quiet, *search, *profileDir, *private); ok {
		os.Exit(code) // -text, -dump (text.go)
	}
	if headlessWithoutOutput(*headless, *out, *dumpDOM, *printPDFOut) && !headlessSave() {
		// (-dump, -save-page and -mcp were handled above)
		warn("-headless needs an output: -o FILE.png, -dump, -dump-dom, -save-page FILE, -print-to-pdf FILE or -mcp")
		os.Exit(2)
	}
	if *headless || *out != "" || *dumpDOM || *printPDFOut != "" {
		if target == "" {
			flag.Usage()
			os.Exit(2)
		}
		forcedDark = *dark
		os.Exit(runHeadlessProfile(runProfile, target, *width, *height, *dpr, *out, *wait, *timeout, *full, *dumpDOM, *scripting, *quiet, *search))
	}
	if gui && wantAutoText() {
		os.Exit(runTUI(target, *scripting, *search, *profileDir, *private)) // no display: text mode (text.go)
	}
	// an explicit -dpr overrides the display scale factor
	uiDPR := 0.0
	uiSearch := "" // the profile's search engine setting unless -search is given
	sizeGiven := false
	flag.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "dpr":
			uiDPR = *dpr
		case "search":
			uiSearch = *search
		case "w", "h":
			sizeGiven = true
		}
	})
	if !*private && handOffToRunning(*profileDir, target) { // instance.go: a browser already has this profile
		os.Exit(0)
	}
	prof := openProfile(*profileDir, *private)
	applyPersonPosture(prof, *profileDir, *private, *noFirstRun) // posture.go
	// the UI language: -ui-lang, the profile's setting or the OS (uilang.go)
	initUILanguage(prof, true)
	// a profile held by an instance that took no hand-off: the window
	// offers to try again (ui/profilelocked.go; Android's shell has its
	// own dialog)
	lockedDir := ""
	if lockedProfileDir != "" && runtime.GOOS != "android" {
		lockedDir = lockedProfileDir
	}
	var nextMu sync.Mutex
	var next *profile.Profile // taken by "Try again"
	retry := func() bool {
		p, err := profile.Open(profile.Options{Dir: lockedDir, LockWait: retryLockWait})
		if err != nil {
			return false
		}
		nextMu.Lock()
		if next != nil {
			next.Close()
		}
		next = p
		nextMu.Unlock()
		return true
	}
	var runErr error
	var sig os.Signal
	platform.RunMain(func() {
		for {
			cfg := ui.Config{
				Width: *width, Height: *height, DPR: uiDPR, Scripting: *scripting, SearchURL: uiSearch,
				Home: target, Quiet: *quiet, ForcedDark: *dark, Profile: prof, Private: *private || prof.Private(), // private: also a locked profile with "Always open private windows"
				FirstRun:        !*noFirstRun && !*private, // ui/firstrun.go: about:welcome once per profile
				RestoreGeometry: !sizeGiven,                // ui/sessionrestore.go: the restored session's window size
			}
			if lockedDir != "" {
				cfg.ProfileInUse, cfg.RetryProfile = lockedDir, retry
			}
			var inst *instanceServer
			if !prof.InMemory() {
				inst = listenInstance(prof.Dir(), ui.OpenExternal) // later launches hand their URLs over (instance.go)
			}
			stopSig := quitOnSignal(prof) // kill or Ctrl+C: windows closed as by Ctrl+Q, the profile saved (profilerun.go)
			runErr = ui.Run(cfg)
			sig = stopSig()
			inst.close()
			nextMu.Lock()
			n := next
			next = nil
			nextMu.Unlock()
			if errors.Is(runErr, ui.ErrReopenProfile) && n != nil && sig == nil {
				// "Try again" got the profile: the temporary session ends
				// and the browser starts again on it
				prof.Close()
				prof, lockedDir, runErr = n, "", nil
				netload.SetDefaultNetworkState(prof.NetworkState())
				applyPersonPosture(prof, *profileDir, false, *noFirstRun)
				initUILanguage(prof, true)
				continue
			}
			if n != nil {
				n.Close()
			}
			if errors.Is(runErr, ui.ErrReopenProfile) {
				runErr = nil
			}
			return
		}
	})
	if err := prof.Close(); err != nil {
		warn("saving profile:", err)
	}
	if runErr != nil {
		warn(runErr)
		os.Exit(1)
	}
	if sig != nil {
		os.Exit(signalExitCode(sig))
	}
}

// retryLockWait bounds the profile-in-use bar's "Try again".
const retryLockWait = 3 * time.Second

// lockedProfileDir is the profile directory openProfileDir found held
// by another instance (the run then uses a temporary private profile).
var lockedProfileDir string

// handOffToRunning gives target (or, without one, a request for a new
// window) to a browser already running on the profile in dir ("": the
// default profile) and reports whether it took it (instance.go). File
// paths are resolved here, against this process's directory.
func handOffToRunning(dir, target string) bool {
	if !handoffSupported() {
		return false
	}
	if dir == "" {
		d, err := profile.DefaultDir()
		if err != nil {
			return false
		}
		dir = d
	}
	var urls []string
	if target != "" {
		u := target
		if fi, err := os.Stat(target); err == nil && fi.Mode().IsRegular() {
			if abs, err := filepath.Abs(target); err == nil {
				u = netload.FilePathToURL(abs)
			}
		}
		urls = []string{u}
	}
	return handOff(dir, urls)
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

// keep main() on the main OS thread (AppKit requirement on macOS;
// on iOS UIKit already owns the main thread and Go runs in goroutines).
func init() {
	if runtime.GOOS != "ios" {
		runtime.LockOSThread()
	}
}

// openProfile opens the GUI's profile (also -text's): in memory for
// -private, else the directory (default profile.DefaultDir()). If another
// instance holds the profile, or it cannot be opened, the browser runs
// with an in-memory profile and says so. Scripts run by default (the
// owner's decision, 2026-12-23) unless the user chose "Blocked" or
// "First-party only" in about:settings; the toolbar's JavaScript button
// changes it per site. -mcp, -headless, -dump and the developer tools
// keep scripts on as well.
func openProfile(dir string, private bool) *profile.Profile {
	p := openProfileDir(dir, private)
	// the browser's own connections (lists, dictionaries, updates, the
	// assistant, the address bar check) follow its secure DNS policy
	netload.SetDefaultNetworkState(p.NetworkState())
	return p
}

func openProfileDir(dir string, private bool) *profile.Profile {
	// in-memory profiles start with the regular profile's settings
	// (search engine, appearance, site settings); changes are not saved
	inMemory := func() *profile.Profile {
		p := profile.OpenInMemoryWithPrefs(profile.ReadPrefs(dir))
		p.InheritSecureDNSFromDir(dir)
		return p
	}
	if runtime.GOOS == "js" {
		return inMemory() // in a web page (web_js.go): no file system
	}
	if private {
		p := profile.OpenPrivate(profile.ReadPrefs(dir))
		p.InheritSecureDNSFromDir(dir)
		return p
	}
	for {
		// a browser still exiting (closed, or killed after a hang) holds
		// the lock a moment longer: wait for it (profilerun.go)
		prof, err := profile.Open(profile.Options{Dir: dir, LockWait: profileLockWait()})
		if err == nil {
			return prof
		}
		locked := errors.Is(err, profile.ErrLocked)
		if locked && askOnLock && askLockedProfile(dir) { // text mode asks (text.go): retry
			continue
		}
		if locked {
			lockedProfileDir = dir
			if lockedProfileDir == "" {
				lockedProfileDir, _ = profile.DefaultDir()
			}
			// keep this prefix stable: the Android shell matches it to
			// offer Retry (android/PROTOCOL.md, Process supervision)
			warn("the profile is in use by another browser instance: this session is temporary and private (nothing will be saved); close the other instance and restart to use your profile")
		} else {
			warn("cannot open profile:", err, "- this session is temporary and private (nothing will be saved)")
		}
		break
	}
	// never a temporary profile that looks like the user's: a private
	// one, so the windows show it (ui: private-window theme and new tab
	// page), with the profile's settings
	p := profile.OpenPrivate(profile.ReadPrefs(dir))
	p.InheritSecureDNSFromDir(dir)
	return p
}

// alwaysPrivate reports the profile's "Always open private windows"
// setting (profile.Prefs.AlwaysPrivate, ui/alwaysprivate.go): the GUI's
// windows then open private (the ui decides, keeping the regular profile
// for "New regular window"), and text mode runs as with -private.
func alwaysPrivate(dir string) bool {
	p, _ := profile.ReadPrefs(dir)
	return p.AlwaysPrivate
}

// forcedDark is the -dark flag for headless mode.
var forcedDark bool

// headlessPrefersDark resolves prefers-color-scheme: dark for headless,
// -dump and -mcp runs. An explicit Theme preference in prof (-profile DIR)
// takes precedence just as in the interactive UI; otherwise
// $BROWSER_COLOR_SCHEME=dark|light overrides the headless default (light,
// without querying the OS desktop portal so captures stay reproducible).
func headlessPrefersDark(prof *profile.Profile) bool {
	if prof != nil {
		switch prof.Prefs().Get().Theme {
		case profile.ThemeDark:
			return true
		case profile.ThemeLight:
			return false
		}
	}
	cs, _ := platform.EnvColorScheme()
	return cs == platform.ColorSchemeDark
}

// runHeadlessProfile is runHeadless with -profile DIR open for the run
// ("": a temporary in-memory profile; profilerun.go).
func runHeadlessProfile(dir, target string, w, h int, dpr float64, out string, wait, timeout time.Duration, full, dumpDOM, scripting, quiet bool, search string) int {
	prof, err := openRunProfile(dir)
	if err != nil {
		warn(err)
		return 1
	}
	defer closeRunProfile(prof) // after the page closed (runHeadless)
	return runHeadless(prof, target, w, h, dpr, out, wait, timeout, full, dumpDOM, scripting, quiet, search)
}

// runHeadless loads target without a window and writes the outputs. prof
// is the -profile DIR profile (nil: none; the page keeps its storage in
// memory).
func runHeadless(prof *profile.Profile, target string, w, h int, dpr float64, out string, wait, timeout time.Duration, full, dumpDOM, scripting, quiet bool, search string) int {
	u := ui.ResolveInput(context.Background(), target, search, nil, time.Second)
	loader := netload.NewLoader()
	if prof != nil {
		loader = prof.NewLoader() // the profile's cookies, cache, HSTS and network settings
	}
	cfg := engine.Config{
		Width: int(float64(w) * dpr), Height: int(float64(h) * dpr), DPR: dpr,
		Loader: loader, Profile: prof, ScriptingEnabled: scripting, ForcedDark: forcedDark,
		PrefersDark: headlessPrefersDark(prof), NoScrollbars: true,
		OnConsole: func(level, msg string) {
			if !quiet {
				fmt.Fprintf(os.Stderr, "console.%s: %s\n", level, engine.TerminalSafe(msg))
			}
		},
	}
	applyMobileFlags(&cfg) // -ua, -mobile (mobileflag.go)
	p := engine.NewPage(cfg)
	defer closeBounded(p)
	p.Navigate(u)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	sig := make(chan os.Signal, 1)
	if len(quitSignals) > 0 { // (Notify without signals would take them all)
		signal.Notify(sig, quitSignals...) // stop and write what is there; the profile is then closed
		defer signal.Stop(sig)
	}
	go func() {
		select {
		case <-sig:
			cancel()
		case <-ctx.Done():
		}
	}()
	if err := p.WaitIdle(ctx); err != nil {
		warn("page did not finish loading:", err)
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
	if headlessSave() {
		code = max(code, writeHeadlessSave(p)) // savepage.go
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
		img, err := snapshotBounded(p, full, 20*time.Second)
		if err != nil {
			warn("screenshot failed:", err)
			return 1
		}
		f, err := os.Create(out)
		if err != nil {
			warn(err)
			return 1
		}
		if err := png.Encode(f, img); err != nil {
			warn(err)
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
		warn("page did not shut down; exiting anyway")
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

// headlessWithoutOutput reports -headless with nothing to produce (no
// screenshot, DOM dump or PDF; the other output modes return earlier): a
// usage error rather than a silent run.
func headlessWithoutOutput(headless bool, out string, dumpDOM bool, printPDF string) bool {
	return headless && out == "" && !dumpDOM && printPDF == ""
}
