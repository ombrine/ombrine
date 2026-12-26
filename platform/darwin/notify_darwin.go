//go:build darwin && !ios

package darwin

import (
	"errors"
	"sync"
	"time"

	"github.com/ebitengine/purego"
)

// Web notifications through UNUserNotificationCenter (platform/notify).
// The framework works only inside an app bundle with a bundle
// identifier: [UNUserNotificationCenter currentNotificationCenter]
// raises (and kills the process) otherwise, so an unbundled binary
// reports ErrNoNotifications and the browser shows its own toast. The
// first notification asks macOS for authorization (the system prompt);
// a refusal makes later ones fail at once. A delegate reports clicks
// (the default action) and lets banners show while the browser is
// frontmost. Dismissals are not reported (that needs a category with
// the custom-dismiss option).

const fwUserNotifications = "/System/Library/Frameworks/UserNotifications.framework/UserNotifications"

// ErrNoNotifications: notifications are not available (no app bundle,
// framework missing, or the user refused them).
var ErrNoNotifications = errors.New("darwin: system notifications unavailable")

const (
	unAuthAlert          = 1 << 2
	unAuthSound          = 1 << 1
	unPresentSound       = 1 << 1
	unPresentList        = 1 << 3
	unPresentBanner      = 1 << 4
	unDismissAction      = "com.apple.UNNotificationDismissActionIdentifier"
	notifAuthTimeout     = 2 * time.Minute
	notifAddTimeout      = 10 * time.Second
	maxNotifIdentifierSz = 128
)

var (
	notifOnce     sync.Once
	notifErr      error
	notifCenter   uintptr
	notifMu       sync.Mutex
	notifHandlers = map[string]func(clicked bool){}
	notifAuthOnce sync.Once
	notifAuthErr  error
)

// notifInit loads the framework, checks the bundle and installs the
// delegate.
func notifInit() error {
	notifOnce.Do(func() {
		if err := loadCapture(); err != nil { // blocks (newBlock) live there
			notifErr = errors.Join(ErrNoNotifications, err)
			return
		}
		if _, err := purego.Dlopen(fwUserNotifications, purego.RTLD_NOW|purego.RTLD_GLOBAL); err != nil {
			notifErr = errors.Join(ErrNoNotifications, err)
			return
		}
		hasID := false
		capPool(func() {
			if b := msg(class("NSBundle"), "mainBundle"); b != 0 {
				hasID = msg(b, "bundleIdentifier") != 0
			}
		})
		if !hasID || !inAppBundle() || class("UNUserNotificationCenter") == 0 {
			notifErr = ErrNoNotifications
			return
		}
		cls, err := defineClass("BrowserGoNotificationDelegate", "NSObject", []string{"UNUserNotificationCenterDelegate"}, []method{
			{"userNotificationCenter:didReceiveNotificationResponse:withCompletionHandler:", notifDidReceive, "v@:@@@?"},
			{"userNotificationCenter:willPresentNotification:withCompletionHandler:", notifWillPresent, "v@:@@@?"},
		})
		if err != nil {
			notifErr = errors.Join(ErrNoNotifications, err)
			return
		}
		capPool(func() {
			notifCenter = msg(class("UNUserNotificationCenter"), "currentNotificationCenter")
			if notifCenter != 0 {
				msg(notifCenter, "retain")
				del := msg(msg(cls, "alloc"), "init") // kept for the process lifetime
				msg(notifCenter, "setDelegate:", del)
			}
		})
		if notifCenter == 0 {
			notifErr = ErrNoNotifications
		}
	})
	return notifErr
}

// callBlock invokes an Objective-C block with pointer-sized arguments.
func callBlock(blk uintptr, args ...uintptr) {
	if blk == 0 {
		return
	}
	lit := (*blockLiteral)(audioPtr(blk))
	a := append([]uintptr{blk}, args...)
	purego.SyscallN(lit.invoke, a...)
}

func notifDidReceive(self, cmd, center, response, handler uintptr) {
	defer callBlock(handler)
	defer func() { _ = recover() }()
	var id, action string
	capPool(func() {
		req := msg(msg(response, "notification"), "request")
		id = labelString(msg(req, "identifier"), maxNotifIdentifierSz)
		action = labelString(msg(response, "actionIdentifier"), 256)
	})
	notifMu.Lock()
	fn := notifHandlers[id]
	if action == unDismissAction {
		delete(notifHandlers, id)
	}
	notifMu.Unlock()
	if fn != nil {
		fn(action != unDismissAction)
	}
}

func notifWillPresent(self, cmd, center, notification, handler uintptr) {
	callBlock(handler, uintptr(unPresentBanner|unPresentList|unPresentSound))
}

// notifAuthorize asks for authorization once (the system prompt).
func notifAuthorize() error {
	notifAuthOnce.Do(func() {
		granted, err := awaitCompletion(sigBlockBoolError, notifAuthTimeout,
			func(blk uintptr) error {
				msg(notifCenter, "requestAuthorizationWithOptions:completionHandler:", uint64(unAuthAlert|unAuthSound), blk)
				return nil
			},
			func(a1, _, _ uintptr) bool { return a1&0xff != 0 },
			nil)
		if err != nil || !granted {
			notifAuthErr = ErrNoNotifications
		}
	})
	return notifAuthErr
}

const sigBlockBoolError = "v@?c@" // void (^)(BOOL, NSError *)

// ShowNotification posts a notification with the given identifier
// (unique per notification). onEvent reports a click (true) or a
// dismissal (false), from any thread. It blocks until the system took
// the request (the first call also waits for the authorization prompt).
func ShowNotification(id, title, subtitle, body string, silent bool, onEvent func(clicked bool)) error {
	if err := notifInit(); err != nil {
		return err
	}
	if len(id) > maxNotifIdentifierSz {
		return errors.New("darwin: notification identifier too long")
	}
	if err := notifAuthorize(); err != nil {
		return err
	}
	notifMu.Lock()
	if len(notifHandlers) >= 256 {
		notifMu.Unlock()
		return ErrNoNotifications
	}
	notifHandlers[id] = onEvent
	notifMu.Unlock()
	failed, err := awaitCompletion(sigBlockError, notifAddTimeout,
		func(blk uintptr) error {
			capPool(func() {
				content := msg(msg(class("UNMutableNotificationContent"), "alloc"), "init")
				msg(content, "setTitle:", nsString(title))
				if subtitle != "" {
					msg(content, "setSubtitle:", nsString(subtitle))
				}
				msg(content, "setBody:", nsString(body))
				if !silent {
					msg(content, "setSound:", msg(class("UNNotificationSound"), "defaultSound"))
				}
				req := msg(class("UNNotificationRequest"), "requestWithIdentifier:content:trigger:", nsString(id), content, uintptr(0))
				msg(notifCenter, "addNotificationRequest:withCompletionHandler:", req, blk)
				release(content)
			})
			return nil
		},
		func(a1, _, _ uintptr) bool { return a1 != 0 },
		nil)
	if err != nil || failed {
		RemoveNotification(id)
		return ErrNoNotifications
	}
	return nil
}

// RemoveNotification removes a delivered or pending notification; its
// handler is forgotten (no event follows).
func RemoveNotification(id string) {
	notifMu.Lock()
	delete(notifHandlers, id)
	notifMu.Unlock()
	if notifInit() != nil {
		return
	}
	capPool(func() {
		arr := msg(class("NSArray"), "arrayWithObject:", nsString(id))
		msg(notifCenter, "removeDeliveredNotificationsWithIdentifiers:", arr)
		msg(notifCenter, "removePendingNotificationRequestsWithIdentifiers:", arr)
	})
}
