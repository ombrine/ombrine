// Package notify shows desktop notifications through the operating
// system: org.freedesktop.Notifications over the session D-Bus (Linux and
// the BSDs), toast notifications through WinRT (Windows 10 and later) and
// UNUserNotificationCenter (macOS, bundled apps only; platform/darwin).
// The browser falls back to its own in-window toast when System returns
// nil or Show fails (ui/notifications.go).
//
// Everything a notification shows comes from web pages: callers pass
// sanitized, clipped text (engine/notifications.go), and the backends
// treat it as plain text (escaped for D-Bus body markup and toast XML).
package notify

import (
	"context"
	"errors"
	"strings"
)

// Notification is one desktop notification.
type Notification struct {
	// AppName is the application name the system shows (default brand.Name).
	AppName string
	// Title is the first line, Body the text under it.
	Title, Body string
	// Source names who sent it: the page's host ("example.com"), shown
	// as an attribution line.
	Source string
	// Silent: no sound. Persistent: stays until the user acts on it.
	Silent, Persistent bool
}

// Event is what happened to a shown notification.
type Event int

const (
	// Clicked: the user clicked the notification (or its default action).
	Clicked Event = iota + 1
	// Closed: it was dismissed, timed out or closed by the system. No
	// event follows.
	Closed
	// Failed: the system refused to show it after Show returned (toast
	// settings, focus assist); the caller may fall back to its own UI.
	// No event follows.
	Failed
)

// Backend shows notifications. Show may block for a round trip to the
// system service (call it off the UI goroutine); events may be called
// from any goroutine. The returned close function removes the
// notification (no Closed event follows it) and may be called more than
// once.
type Backend interface {
	Show(ctx context.Context, n Notification, events func(Event)) (close func(), err error)
}

// ErrUnavailable is returned by Show when the system cannot show
// notifications (no service, not allowed, missing app identity).
var ErrUnavailable = errors.New("notify: system notifications unavailable")

// System returns the operating system's backend, nil when there is none
// (headless, $BROWSER_NOTIFY=none). It is cheap: connections are made on
// the first Show.
// In the Android app it is the shell's NotificationManager (host.go).
func System() Backend {
	if b := hostBackend(); b != nil {
		return b
	}
	return system()
}

// clip shortens s to at most n bytes on a rune boundary.
func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xc0 == 0x80 {
		n--
	}
	return s[:n]
}

// toastXML is the Windows toast document of n (ToastGeneric: title,
// body and an attribution line; long duration when persistent; silent
// audio when silent).
func toastXML(n Notification) string {
	var b strings.Builder
	b.WriteString("<toast")
	if n.Persistent {
		b.WriteString(` duration="long"`)
	}
	b.WriteString(`><visual><binding template="ToastGeneric"><text>`)
	b.WriteString(xmlEscape(clip(n.Title, 1000)))
	b.WriteString("</text>")
	if n.Body != "" {
		b.WriteString("<text>")
		b.WriteString(xmlEscape(clip(n.Body, 4000)))
		b.WriteString("</text>")
	}
	if n.Source != "" {
		b.WriteString(`<text placement="attribution">`)
		b.WriteString(xmlEscape(clip(n.Source, 300)))
		b.WriteString("</text>")
	}
	b.WriteString("</binding></visual>")
	if n.Silent {
		b.WriteString(`<audio silent="true"/>`)
	}
	b.WriteString("</toast>")
	return b.String()
}

// xmlEscape escapes text for XML content and attribute values (toast
// XML, D-Bus body markup).
func xmlEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '&':
			b.WriteString("&amp;")
		case '<':
			b.WriteString("&lt;")
		case '>':
			b.WriteString("&gt;")
		case '"':
			b.WriteString("&quot;")
		case '\'':
			b.WriteString("&apos;")
		default:
			// XML 1.0 forbids most C0 controls even as references
			if r < 0x20 && r != '\n' && r != '\t' || r == 0xfffe || r == 0xffff {
				continue
			}
			b.WriteRune(r)
		}
	}
	return b.String()
}
