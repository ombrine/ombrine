//go:build !windows && !darwin

package platform

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"browser/platform/internal/hostsvc"
	"browser/platform/pipewire"
	"browser/platform/pulse"
	"browser/platform/v4l2"
	waylandwin "browser/platform/wayland"
	"browser/platform/x11"
)

// Linux/BSD capture: cameras through V4L2 (platform/v4l2), microphones and
// audio outputs through the PulseAudio native protocol (platform/pulse,
// also pipewire-pulse), screens through X11 (MIT-SHM/Composite,
// platform/x11) or, in a Wayland session, the ScreenCast portal and
// PipeWire (platform/pipewire, platform/internal/xdgportal).
type unixCapture struct{ noCapture }

var unixCaptureBackend CaptureBackend = unixCapture{}

func nativeCapture() CaptureBackend {
	if h := hostsvc.Get(); h != nil && h.Capture != nil {
		return h.Capture
	}
	return unixCaptureBackend
}

// Devices merges the audio devices of the sound server with the V4L2
// cameras. A missing sound server or V4L2 support only removes those
// devices: the error is returned only when neither backend answered.
func (unixCapture) Devices() ([]DeviceInfo, error) {
	audio, aerr := pulse.Devices()
	video, verr := v4l2.Devices()
	if aerr != nil && verr != nil {
		if errors.Is(aerr, ErrNoCapture) && errors.Is(verr, ErrNoCapture) {
			return nil, nil
		}
		return nil, errors.Join(aerr, verr)
	}
	return append(audio, video...), nil
}

// WatchDevices subscribes to both backends; each coalesces its own bursts.
// When no sound server is reachable yet, the audio subscription is
// retried every pulseWatchRetry (a server started after the browser then
// shows up, with one notification).
func (unixCapture) WatchDevices(fn func()) (cancel func()) {
	if fn == nil {
		return func() {}
	}
	vcancel := v4l2.Watch(fn)
	stop := make(chan struct{})
	var mu sync.Mutex
	var acancel func()
	if c, err := pulse.Watch(fn); err == nil {
		acancel = c
	} else {
		go func() {
			t := time.NewTicker(pulseWatchRetry)
			defer t.Stop()
			for {
				select {
				case <-stop:
					return
				case <-t.C:
				}
				c, err := pulse.Watch(fn)
				if err != nil {
					continue
				}
				mu.Lock()
				select {
				case <-stop:
					mu.Unlock()
					c()
					return
				default:
				}
				acancel = c
				mu.Unlock()
				fn() // the server's devices appeared
				return
			}
		}()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			vcancel()
			mu.Lock()
			close(stop)
			c := acancel
			mu.Unlock()
			if c != nil {
				c()
			}
		})
	}
}

const pulseWatchRetry = 5 * time.Second

func (unixCapture) OpenCamera(id string, want VideoFormat) (VideoCapture, error) {
	if id != "" && !strings.HasPrefix(id, "v4l2:") {
		return nil, ErrDeviceNotFound
	}
	return v4l2.Open(id, want)
}

func (unixCapture) OpenAudioInput(c AudioCaptureConfig) (AudioCapture, error) {
	if c.DeviceID != "" && !strings.HasPrefix(c.DeviceID, "pulse:") {
		return nil, ErrDeviceNotFound
	}
	s, err := pulse.OpenRecord(c)
	if err != nil {
		return nil, err
	}
	return s, nil
}

// ScreenCapture uses X11 for X11 windows and X11 sessions. In a Wayland
// session an X11 capture would only see XWayland clients, so the portal
// is used there (see wayland capture below).
func (unixCapture) ScreenCapture(w Window) (ScreenCapturer, error) {
	wayland := os.Getenv("XDG_SESSION_TYPE") == "wayland"
	if xw, ok := w.(*x11.Window); ok && xw != nil {
		if wayland {
			// XWayland: X11 capture would see only X clients.
			return pipewire.NewPortalScreenCapturer(fmt.Sprintf("x11:%x", xw.ID())), nil
		}
		return x11.NewScreenCapturer(xw)
	}
	_, isWayland := w.(*waylandwin.Window)
	if isWayland || wayland || (w == nil && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") != "") {
		return waylandScreenCapture(w)
	}
	return x11.NewScreenCapturer(nil)
}

// waylandScreenCapture returns the portal-backed capturer (the OS picks
// the source). The dialog is not parented to the browser window yet: that
// needs an xdg-foreign handle from platform/wayland (platform/TODO.md).
func waylandScreenCapture(w Window) (ScreenCapturer, error) {
	return pipewire.NewPortalScreenCapturer(""), nil
}
