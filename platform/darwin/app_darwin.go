//go:build darwin && !ios

package darwin

// NSApplication setup, the main-thread event loop and dispatch of work
// from other goroutines onto the main thread.
//
// Threading model: AppKit must be used from the process's main thread.
// Go starts main() on that thread, and the package init below locks the
// main goroutine to it. RunMain (called from main) runs [NSApp run] on
// the main thread and the application's own code on a new goroutine;
// every Window method marshals its AppKit calls to the main thread with
// dispatch_async_f / dispatch_sync_f on the main dispatch queue, which
// the main run loop services in all common modes (including live resize
// and menu tracking).

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/ebitengine/purego"

	"browser/internal/product"
	"browser/platform/internal/ptypes"
)

func init() {
	// Package initialisation runs on the main goroutine, which the Go
	// runtime starts on the main OS thread; keep it there so that
	// RunMain, called from main, owns the thread AppKit requires.
	runtime.LockOSThread()
}

// ErrNoGUI is returned by Open when there is no window-server session
// (e.g. logged in over SSH) or the Cocoa libraries cannot be loaded.
var ErrNoGUI = errors.New("darwin: no GUI session (WindowServer not available)")

// ErrNoMainLoop is returned by Open when RunMain is not running the
// Cocoa event loop on the main thread.
var ErrNoMainLoop = errors.New("darwin: the Cocoa event loop is not running: call platform.RunMain from main() (see platform/darwin/README.md)")

// ErrClosed is returned when using a closed window.
var ErrClosed = errors.New("darwin: window closed")

var app struct {
	running atomic.Bool // [NSApp run] active on the main thread
	stopped atomic.Bool // loop finished: no more main-thread work possible
	// loopDone is closed when [NSApp run] returns; waiters in mainSync
	// select on it so they can never hang on an undrained queue.
	loopDone   chan struct{}
	policyOnce sync.Once // activation policy set on the first Open
	nsApp      uintptr
	once       sync.Once
	err        error

	mu      sync.Mutex
	windows map[uintptr]*Window // by NSView and by delegate object
}

// GUIAvailable reports whether this process can talk to the window
// server: the Cocoa libraries load and CGSessionCopyCurrentDictionary
// returns a session (it returns NULL outside a GUI login session, e.g.
// over SSH).
func GUIAvailable() bool {
	if load() != nil {
		return false
	}
	d := cgSessionCopyCurrentDictionary()
	if d == 0 {
		return false
	}
	cfRelease(d)
	return true
}

// IsMainThread reports whether the caller runs on the process's main
// thread.
func IsMainThread() bool {
	return load() == nil && pthread_main_np() != 0
}

// RunMain runs fn while the Cocoa event loop runs on the main thread,
// and returns when fn returns. It must be called from main() (on the
// main goroutine, which this package locks to the main thread at init).
//
// When there is no GUI session, or RunMain is not called on the main
// thread, fn simply runs on the calling goroutine (Open then fails with
// ErrNoGUI / ErrNoMainLoop), so headless modes keep working.
func RunMain(fn func()) {
	runtime.LockOSThread()
	if !IsMainThread() || !GUIAvailable() || app.running.Load() {
		fn()
		return
	}
	if err := initApp(); err != nil {
		fmt.Fprintln(os.Stderr, "darwin:", err)
		fn()
		return
	}
	app.loopDone = make(chan struct{})
	app.stopped.Store(false)
	app.running.Store(true)
	go func() {
		defer mainAsync(stopApp)
		fn()
	}()
	withPool(func() { msg(app.nsApp, "run") })
	app.running.Store(false)
	app.stopped.Store(true)
	close(app.loopDone)
}

// stopApp ends [NSApp run] (main thread). -stop: only takes effect after
// the next event is processed, so post an application-defined event.
func stopApp() {
	msg(app.nsApp, "stop:", uintptr(0))
	postWakeEvent()
}

// postWakeEvent posts an NSEventTypeApplicationDefined event to wake
// the run loop (main thread).
func postWakeEvent() {
	const nsEventTypeApplicationDefined = 15
	ev := msg(class("NSEvent"),
		"otherEventWithType:location:modifierFlags:timestamp:windowNumber:context:subtype:data1:data2:",
		uint64(nsEventTypeApplicationDefined), nsPoint{}, uint64(0), float64(0), int64(0),
		uintptr(0), int16(0), int64(0), int64(0))
	if ev != 0 {
		msg(app.nsApp, "postEvent:atStart:", ev, true)
	}
}

// --- main-thread dispatch ------------------------------------------------

var (
	taskMu     sync.Mutex
	tasks      = map[uintptr]func(){}
	taskSeq    uintptr
	trampoline uintptr
	trampOnce  sync.Once
)

// dispatchTrampoline is the dispatch_function_t for all dispatched
// tasks; ctx is the task key.
func dispatchTrampoline(ctx uintptr) {
	taskMu.Lock()
	fn := tasks[ctx]
	delete(tasks, ctx)
	taskMu.Unlock()
	if fn != nil {
		fn()
	}
}

func addTask(fn func()) uintptr {
	trampOnce.Do(func() { trampoline = purego.NewCallback(dispatchTrampoline) })
	taskMu.Lock()
	taskSeq++
	if taskSeq == 0 {
		taskSeq = 1
	}
	k := taskSeq
	tasks[k] = fn
	taskMu.Unlock()
	return k
}

// guarded runs fn in an autorelease pool and converts a panic into an
// error, so that no Go panic unwinds into Objective-C frames.
func guarded(where string, fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin: panic in %s: %v", where, r)
			fmt.Fprintln(os.Stderr, err)
		}
	}()
	withPool(fn)
	return nil
}

// mainSync runs fn on the main thread and waits for it.
func mainSync(fn func()) error {
	if err := load(); err != nil {
		return err
	}
	if pthread_main_np() != 0 {
		return guarded("main-thread call", fn)
	}
	if !app.running.Load() || app.stopped.Load() {
		return ErrNoMainLoop
	}
	// dispatch_async_f + channel rather than dispatch_sync_f, so that a
	// call racing with the end of the loop returns ErrNoMainLoop instead
	// of blocking forever on a queue nobody drains.
	done := make(chan error, 1)
	k := addTask(func() { done <- guarded("main-thread call", fn) })
	dispatch_async_f(mainQueue, k, trampoline)
	select {
	case err := <-done:
		return err
	case <-app.loopDone:
		select {
		case err := <-done:
			return err
		default:
		}
		taskMu.Lock()
		delete(tasks, k)
		taskMu.Unlock()
		return ErrNoMainLoop
	}
}

// mainAsync schedules fn on the main thread without waiting.
func mainAsync(fn func()) {
	if load() != nil {
		return
	}
	if app.stopped.Load() {
		return
	}
	k := addTask(func() { _ = guarded("main-thread task", fn) })
	dispatch_async_f(mainQueue, k, trampoline)
}

// --- application object, delegate and menu -------------------------------

// initApp creates the shared application (main thread, once).
func initApp() error {
	app.once.Do(func() {
		var err error
		if perr := guarded("initApp", func() { err = doInitApp() }); perr != nil {
			err = perr
		}
		app.err = err
		if app.err == nil && app.nsApp == 0 {
			app.err = errors.New("darwin: NSApplication not created")
		}
	})
	return app.err
}

func doInitApp() error {
	if err := defineClasses(); err != nil {
		return err
	}
	nsApp := msg(class("BrowserGoApplication"), "sharedApplication")
	if nsApp == 0 {
		return errors.New("darwin: [NSApplication sharedApplication] returned nil")
	}
	delegate := allocInit("BrowserGoAppDelegate")
	msg(nsApp, "setDelegate:", delegate) // weak reference: keep +1 forever
	// light/dark appearance changes (theme_darwin.go)
	if center := msg(class("NSDistributedNotificationCenter"), "defaultCenter"); center != 0 {
		withPool(func() {
			msg(center, "addObserver:selector:name:object:", delegate, sel("themeChanged:"),
				nsString("AppleInterfaceThemeChangedNotification"), uintptr(0))
		})
	}
	// No "Show Tab Bar"/"Show All Tabs" in the View menu: the browser has
	// its own tabs (native window tabbing would group our windows).
	if c := class("NSWindow"); c != 0 && msgBool(c, "respondsToSelector:", sel("setAllowsAutomaticWindowTabbing:")) {
		msg(c, "setAllowsAutomaticWindowTabbing:", false)
	}
	buildMenu(nsApp)
	app.nsApp = nsApp
	return nil
}

var (
	classesOnce sync.Once
	classesErr  error
)

// defineClasses registers the Objective-C classes implemented in Go.
func defineClasses() error {
	classesOnce.Do(func() {
		if _, err := defineClass("BrowserGoApplication", "NSApplication", nil, []method{
			{"sendEvent:", appSendEvent, "v@:@"},
		}); err != nil {
			classesErr = err
			return
		}
		if _, err := defineClass("BrowserGoAppDelegate", "NSObject", []string{"NSApplicationDelegate"}, []method{
			{"applicationShouldTerminate:", appShouldTerminate, "Q@:@"},
			{"applicationDidFinishLaunching:", appDidFinishLaunching, "v@:@"},
			{"applicationShouldTerminateAfterLastWindowClosed:", appTerminateAfterLastWindow, "B@:@"},
			{"themeChanged:", appThemeChanged, "v@:@"}, // theme_darwin.go
		}); err != nil {
			classesErr = err
			return
		}
		if _, err := defineClass("BrowserGoWindowDelegate", "NSObject", []string{"NSWindowDelegate"}, windowDelegateMethods()); err != nil {
			classesErr = err
			return
		}
		if _, err := defineClass("BrowserGoView", "NSView", []string{"NSTextInputClient"}, viewMethods()); err != nil {
			classesErr = err
			return
		}
	})
	return classesErr
}

// appSendEvent works around AppKit not delivering keyUp: for keys
// released while Command is held: forward them to the key window.
func appSendEvent(self, cmd, event uintptr) {
	defer recoverCallback("sendEvent:")
	const nsEventTypeKeyUp = 11
	if event != 0 && msg(event, "type") == nsEventTypeKeyUp && msg(event, "modifierFlags")&flagCommand != 0 {
		if kw := msg(self, "keyWindow"); kw != 0 {
			msg(kw, "sendEvent:", event)
			return
		}
	}
	sup := objcSuper{receiver: self, superClass: class("NSApplication")}
	sendSuper(&sup, sel("sendEvent:"), event)
	runtime.KeepAlive(&sup)
}

// appShouldTerminate handles Quit (⌘Q, logout): ask every window to
// close (CloseEvent) and let the application decide; with no window
// open, end the event loop so RunMain returns. AppKit is never allowed
// to exit() the process itself (that would skip the caller's cleanup),
// so the answer is always NSTerminateCancel.
func appShouldTerminate(self, cmd, sender uintptr) (reply uint64) {
	reply = 0 // NSTerminateCancel
	defer recoverCallback("applicationShouldTerminate:")
	app.mu.Lock()
	seen := map[*Window]bool{}
	for _, w := range app.windows {
		if !seen[w] {
			seen[w] = true
			w.q.push(ptypes.CloseEvent{})
		}
	}
	app.mu.Unlock()
	if len(seen) == 0 {
		stopApp()
	}
	return 0
}

func appDidFinishLaunching(self, cmd, note uintptr) {
	defer recoverCallback("applicationDidFinishLaunching:")
	app.mu.Lock()
	n := len(app.windows)
	app.mu.Unlock()
	if n > 0 {
		activateApp()
	}
}

func appTerminateAfterLastWindow(self, cmd, sender uintptr) bool { return false }

// becomeForegroundApp makes the process a regular (Dock, menu bar)
// application and activates it; called on the first Open, so headless
// runs inside RunMain never steal focus (main thread).
func becomeForegroundApp() {
	app.policyOnce.Do(func() {
		const nsApplicationActivationPolicyRegular = 0
		msg(app.nsApp, "setActivationPolicy:", int64(nsApplicationActivationPolicyRegular))
		setDefaultDockIcon() // dockicon_darwin.go: the logo when not in a bundle
	})
	activateApp()
}

// activateApp brings the application to the front.
func activateApp() {
	if app.nsApp == 0 {
		return
	}
	if msgBool(app.nsApp, "respondsToSelector:", sel("activateIgnoringOtherApps:")) {
		msg(app.nsApp, "activateIgnoringOtherApps:", true)
	} else if msgBool(app.nsApp, "respondsToSelector:", sel("activate")) {
		msg(app.nsApp, "activate")
	}
}

// recoverCallback must be deferred first in every function called from
// Objective-C: a Go panic must never unwind through Objective-C frames.
func recoverCallback(where string) {
	if r := recover(); r != nil {
		fmt.Fprintf(os.Stderr, "darwin: panic in %s callback: %v\n", where, r)
	}
}

// appName is the product name used in the menu bar ("About X", "Hide
// X", "Quit X"). AppKit titles the application menu itself from the
// bundle's CFBundleName (or the process name when unbundled).
func appName() string { return product.Name }

// menuActions are the items of the menu bar that deliver a shortcut or a
// command, indexed by their NSMenuItem tag (written once by buildMenu on
// the main thread before the menu exists, read-only afterwards).
var menuActions []menuItem

// menuOptional holds the NSMenuItems of optional items by command name
// (main thread only).
var menuOptional = map[string]uintptr{}

// buildMenu installs the menu bar of appMenus (menu.go). Shortcut and
// command items go to the first responder (our view: viewMenuShortcut,
// viewMenuCommand), so they are disabled while no browser window is key;
// the Edit actions are the view's edit handlers.
func buildMenu(nsApp uintptr) {
	menubar := allocInit("NSMenu")
	menuActions = menuActions[:0]
	for _, def := range appMenus(appName()) {
		top := allocInit("NSMenuItem")
		msg(menubar, "addItem:", top)
		release(top)
		sub := msg(msg(class("NSMenu"), "alloc"), "initWithTitle:", nsString(def.Title))
		msg(top, "setSubmenu:", sub)
		release(sub)
		for _, it := range def.Items {
			if it.Title == "" {
				msg(sub, "addItem:", msg(class("NSMenuItem"), "separatorItem"))
				continue
			}
			action := it.Action
			tag := -1
			switch {
			case it.Command != "":
				action, tag = "browserGoMenuCommand:", len(menuActions)
				menuActions = append(menuActions, it)
			case action == "":
				action, tag = "browserGoMenuShortcut:", len(menuActions)
				menuActions = append(menuActions, it)
			}
			item := msg(sub, "addItemWithTitle:action:keyEquivalent:", nsString(it.Title), sel(action), nsString(it.Key))
			if item == 0 {
				continue
			}
			if it.Key != "" {
				msg(item, "setKeyEquivalentModifierMask:", it.modifierMask())
			}
			if tag >= 0 {
				msg(item, "setTag:", int64(tag))
			}
			if it.Optional {
				menuOptional[it.Command] = item
				msg(item, "setHidden:", !menuItemShown(it))
			}
		}
		switch def.Role {
		case "window":
			msg(nsApp, "setWindowsMenu:", sub)
		case "help":
			msg(nsApp, "setHelpMenu:", sub)
		}
	}
	msg(nsApp, "setMainMenu:", menubar)
	release(menubar)
}
