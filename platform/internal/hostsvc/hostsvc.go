// Package hostsvc lets a window backend that is also the gateway to the
// operating system's services (platform/android: everything goes through
// the Java shell's socket) provide them to the platform packages whose
// API is process-wide rather than per window: platform/keyring
// (keyring.Open), platform/notify (notify.System), platform/shell
// (OpenFile), platform.PreferredLanguages and platform.OpenAudio.
//
// The backend calls Set when its connection is up; those packages call
// Get first and fall back to their usual implementation when it is nil.
// Every function of a Host must be safe for concurrent use, bounded in
// time, and return an error (never panic) once the connection is gone.
package hostsvc

import (
	"sync/atomic"

	"browser/platform/internal/ptypes"
)

// Keyring wraps and unwraps the password store's data key (the
// platform/keyring Protector interface, repeated to avoid an import
// cycle).
type Keyring interface {
	Name() string
	Protect(id string, key []byte) ([]byte, error)
	Unprotect(id string, blob []byte) ([]byte, error)
}

// Notification event codes (the values of notify.Event).
const (
	NotifyClicked = 1
	NotifyClosed  = 2
	NotifyFailed  = 3
)

// Notifier shows system notifications (platform/notify Backend, with the
// fields of notify.Notification spelled out).
type Notifier interface {
	Notify(title, body, source string, silent bool, events func(code int)) (close func(), err error)
}

// Opener hands things to other applications.
type Opener interface {
	// OpenFile opens a local file (a finished download) with the
	// application the system picks.
	OpenFile(path string) error
	// OpenURI opens a URI another application handles (mailto:, tel:,
	// intent links, market: links).
	OpenURI(uri string) error
	// Share opens the system share sheet with text (a URL and a title).
	Share(title, text string) error
}

// Publisher copies a finished download into the system's shared
// Downloads collection (Android MediaStore), where the user's other apps
// and the system Files app see it. It blocks until the copy is done.
type Publisher interface {
	PublishDownload(path, name, mime string) error
}

// Host is the set of services a backend provides; nil fields are not
// provided.
type Host struct {
	Keyring   Keyring
	Notifier  Notifier
	Opener    Opener
	Publisher Publisher
	Languages func() []string
	// Audio opens an audio output stream (platform.OpenAudio); errors
	// wrap ptypes.ErrNoAudio when the host has no output for it.
	Audio func(ptypes.AudioConfig) (ptypes.AudioStream, error)
	// Capture provides camera, microphone and OS permission handling
	// (platform.Devices, OpenCamera, OpenAudioInput, RequestOSCapturePermission).
	Capture ptypes.CaptureBackend
}

var cur atomic.Pointer[Host]

// Set installs h (nil removes it).
func Set(h *Host) { cur.Store(h) }

// Get returns the installed Host, nil when none.
func Get() *Host { return cur.Load() }
