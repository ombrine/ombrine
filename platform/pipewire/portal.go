package pipewire

import (
	"context"
	"image"
	"sync"
	"time"

	"browser/platform/internal/ptypes"
	"browser/platform/internal/xdgportal"
)

// PortalScreenCapturer is the Wayland ScreenCapturer: the desktop's
// ScreenCast portal shows its own picker, then the picked stream is
// consumed over PipeWire.
type PortalScreenCapturer struct {
	// ParentWindow is the portal parent window identifier ("x11:<hex
	// xid>", "wayland:<xdg-foreign handle>" or "").
	ParentWindow string
	// StartTimeout bounds the portal dialog (0: the portal default).
	StartTimeout time.Duration
}

// NewPortalScreenCapturer returns a capturer whose portal dialogs are
// parented to parentWindow.
func NewPortalScreenCapturer(parentWindow string) *PortalScreenCapturer {
	return &PortalScreenCapturer{ParentWindow: parentWindow}
}

var _ ptypes.ScreenCapturer = (*PortalScreenCapturer)(nil)

// SystemPicker is true: the portal picks the source.
func (p *PortalScreenCapturer) SystemPicker() bool { return true }

// Sources is empty: sources are picked in the portal dialog.
func (p *PortalScreenCapturer) Sources() ([]ptypes.DisplaySource, error) { return nil, nil }

// Thumbnail is not available with a system picker.
func (p *PortalScreenCapturer) Thumbnail(id string, max image.Point) (*image.RGBA, error) {
	return nil, ptypes.ErrNoCapture
}

// Open runs the portal flow (blocking while the dialog is open) and
// consumes the picked stream. id must be "".
func (p *PortalScreenCapturer) Open(id string, fps float64, cursor bool) (ptypes.VideoCapture, error) {
	return p.OpenContext(context.Background(), id, fps, cursor)
}

// OpenContext is Open with a context that cancels the portal flow.
func (p *PortalScreenCapturer) OpenContext(ctx context.Context, id string, fps float64, cursor bool) (ptypes.VideoCapture, error) {
	if id != "" {
		return nil, ptypes.ErrDeviceNotFound
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	conn, err := xdgportal.DialPortal(dctx)
	cancel()
	if err != nil {
		return nil, ptypes.ErrNoCapture
	}
	sess, err := xdgportal.StartScreenCast(ctx, conn, xdgportal.ScreenCastOptions{
		ParentWindow: p.ParentWindow, Cursor: cursor, StartTimeout: p.StartTimeout,
	})
	if err != nil {
		conn.Close()
		return nil, err
	}
	release := func() {
		sess.Close()
		conn.Close()
	}
	st := sess.Streams[0]
	fd := sess.TakePipeWireFD()
	vc, err := ConsumeWith(fd, st.NodeID, ptypes.VideoFormat{Width: st.Width, Height: st.Height, FPS: fps},
		Options{Props: map[string]string{"media.role": "Screen"}})
	if err != nil {
		release()
		return nil, err
	}
	return newSessionCapture(vc, release), nil
}

// sessionCapture ends the portal session with the capture.
type sessionCapture struct {
	ptypes.VideoCapture
	once    sync.Once
	release func()
}

func newSessionCapture(vc ptypes.VideoCapture, release func()) *sessionCapture {
	s := &sessionCapture{VideoCapture: vc, release: release}
	go func() {
		<-vc.Done()
		s.once.Do(s.release)
	}()
	return s
}

// Close closes the capture; the portal session ends once the capture's
// goroutine has exited (Close itself returns at once).
func (s *sessionCapture) Close() error { return s.VideoCapture.Close() }
