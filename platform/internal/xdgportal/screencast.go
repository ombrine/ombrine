package xdgportal

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"browser/internal/brand"
	"browser/platform/internal/dbus"
	"browser/platform/internal/ptypes"
)

// ScreenCast portal (org.freedesktop.portal.ScreenCast): how screen
// sharing works on Wayland desktops. The flow is CreateSession,
// SelectSources, Start (the portal shows its picker), then
// OpenPipeWireRemote, whose fd is a PipeWire connection that can see only
// the picked stream nodes. Each of the first three answers through a
// Request object's Response signal.

const (
	screenCastIf = "org.freedesktop.portal.ScreenCast"
	requestIf    = "org.freedesktop.portal.Request"
	sessionIf    = "org.freedesktop.portal.Session"
	requestPath  = "/org/freedesktop/portal/desktop/request/"

	// DefaultStartTimeout bounds Start, which waits for the user in the
	// portal dialog.
	DefaultStartTimeout = 5 * time.Minute
	// DefaultStepTimeout bounds every other portal round trip.
	DefaultStepTimeout = 10 * time.Second

	maxStreams = 16
)

// Source types (AvailableSourceTypes / SelectSources "types").
const (
	SourceMonitor = 1
	SourceWindow  = 2
	SourceVirtual = 4
)

// Cursor modes (AvailableCursorModes / SelectSources "cursor_mode").
const (
	CursorHidden   = 1
	CursorEmbedded = 2
	CursorMetadata = 4
)

// ScreenCastOptions configure StartScreenCast. Zero values give the
// defaults.
type ScreenCastOptions struct {
	// ParentWindow is the portal's parent window identifier:
	// "x11:<hex xid>", "wayland:<xdg-foreign handle>" or "".
	ParentWindow string
	// Types is a mask of SourceMonitor/SourceWindow (default both).
	Types uint32
	// Cursor asks for the cursor drawn into the frames (when the portal
	// supports it).
	Cursor bool
	// StartTimeout bounds the dialog (default DefaultStartTimeout);
	// StepTimeout every other step (default DefaultStepTimeout). ctx
	// cancels everything.
	StartTimeout, StepTimeout time.Duration
}

// ScreenCastStream is one picked stream.
type ScreenCastStream struct {
	NodeID     uint32 // PipeWire node id on the remote
	Width      int    // 0 when the portal did not say
	Height     int
	X, Y       int    // position in the compositor space (monitors)
	SourceType uint32 // SourceMonitor, SourceWindow or SourceVirtual (0: unknown)
}

// ScreenCastSession is a started screen cast. Close it when done: that
// ends the portal session (and the compositor's sharing indicator).
type ScreenCastSession struct {
	conn    *PortalConn
	handle  dbus.ObjectPath
	Streams []ScreenCastStream

	mu     sync.Mutex
	fd     int
	closed bool
}

// TakePipeWireFD returns the PipeWire remote fd; the caller owns it from
// then on (a second call returns -1).
func (s *ScreenCastSession) TakePipeWireFD() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	fd := s.fd
	s.fd = -1
	return fd
}

// Close ends the portal session and closes the fd if it was not taken.
func (s *ScreenCastSession) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	fd := s.fd
	s.fd = -1
	s.mu.Unlock()
	closeFDs([]int{fd})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := s.conn.Call(ctx, portalDest, s.handle, sessionIf, "Close", "")
	return err
}

// StartScreenCast runs the portal flow on conn. A refusal in the dialog
// returns ptypes.ErrCaptureDenied; a missing portal (or one without
// ScreenCast) ptypes.ErrNoCapture.
func StartScreenCast(ctx context.Context, conn *PortalConn, o ScreenCastOptions) (*ScreenCastSession, error) {
	if o.StartTimeout <= 0 {
		o.StartTimeout = DefaultStartTimeout
	}
	if o.StepTimeout <= 0 {
		o.StepTimeout = DefaultStepTimeout
	}
	if o.Types == 0 {
		o.Types = SourceMonitor | SourceWindow
	}
	pctx, cancel := context.WithTimeout(ctx, o.StepTimeout)
	version, types, cursors := screenCastProps(pctx, conn)
	cancel()
	if types != 0 {
		if o.Types&types == 0 {
			return nil, fmt.Errorf("%w: portal offers source types %#x", ptypes.ErrNoCapture, types)
		}
		o.Types &= types
	}

	// CreateSession
	sessionToken := newToken()
	res, err := portalRequest(ctx, conn, o.StepTimeout, screenCastIf, "CreateSession", func(tok string) (dbus.Signature, []any) {
		return "a{sv}", []any{map[string]dbus.Variant{
			"handle_token":         dbus.MakeVariant(tok),
			"session_handle_token": dbus.MakeVariant(sessionToken),
		}}
	})
	if err != nil {
		return nil, err
	}
	sh, _ := variantString(res["session_handle"])
	if sh == "" || !strings.HasPrefix(sh, "/") {
		return nil, fmt.Errorf("%w: CreateSession returned no session", ptypes.ErrNoCapture)
	}
	s := &ScreenCastSession{conn: conn, handle: dbus.ObjectPath(sh), fd: -1}
	fail := func(err error) (*ScreenCastSession, error) {
		s.Close()
		return nil, err
	}

	// SelectSources
	opts := map[string]dbus.Variant{
		"types":    dbus.MakeVariant(o.Types),
		"multiple": dbus.MakeVariant(false),
	}
	if version >= 2 {
		mode := uint32(CursorHidden)
		if o.Cursor {
			mode = CursorEmbedded
		}
		if cursors == 0 || cursors&mode != 0 {
			opts["cursor_mode"] = dbus.MakeVariant(mode)
		}
	}
	if version >= 4 {
		opts["persist_mode"] = dbus.MakeVariant(uint32(0))
	}
	if _, err := portalRequest(ctx, conn, o.StepTimeout, screenCastIf, "SelectSources", func(tok string) (dbus.Signature, []any) {
		opts["handle_token"] = dbus.MakeVariant(tok)
		return "oa{sv}", []any{s.handle, opts}
	}); err != nil {
		return fail(err)
	}

	// Start: the user picks in the portal dialog.
	res, err = portalRequest(ctx, conn, o.StartTimeout, screenCastIf, "Start", func(tok string) (dbus.Signature, []any) {
		return "osa{sv}", []any{s.handle, o.ParentWindow, map[string]dbus.Variant{"handle_token": dbus.MakeVariant(tok)}}
	})
	if err != nil {
		return fail(err)
	}
	s.Streams = parseStreams(res["streams"])
	if len(s.Streams) == 0 {
		return fail(fmt.Errorf("%w: no stream picked", ptypes.ErrCaptureDenied))
	}

	// OpenPipeWireRemote
	octx, ocancel := context.WithTimeout(ctx, o.StepTimeout)
	fd, err := conn.callFD(octx, portalDest, portalPath, screenCastIf, "OpenPipeWireRemote", "oa{sv}",
		s.handle, map[string]dbus.Variant{})
	ocancel()
	if err != nil {
		return fail(fmt.Errorf("%w: OpenPipeWireRemote: %v", ptypes.ErrNoCapture, err))
	}
	s.mu.Lock()
	s.fd = fd
	s.mu.Unlock()
	return s, nil
}

// screenCastProps reads the interface's version, AvailableSourceTypes
// and AvailableCursorModes (0 when unknown).
func screenCastProps(ctx context.Context, conn *PortalConn) (version, types, cursors uint32) {
	get := func(name string) uint32 {
		v, err := conn.GetProperty(ctx, portalDest, portalPath, screenCastIf, name)
		if err != nil {
			return 0
		}
		u, _ := unwrap(v).(uint32)
		return u
	}
	return get("version"), get("AvailableSourceTypes"), get("AvailableCursorModes")
}

// newToken returns a fresh handle token (a valid object path element).
func newToken() string {
	var b [8]byte
	rand.Read(b[:])
	return brand.ID + "_" + hex.EncodeToString(b[:])
}

// senderPath is the unique name as it appears in request paths.
func senderPath(unique string) string {
	return strings.ReplaceAll(strings.TrimPrefix(unique, ":"), ".", "_")
}

// portalRequest calls a portal method that answers with a Request, and
// waits (up to timeout, or ctx) for its Response. It returns the results
// of a successful response; a cancelled or refused one gives
// ErrCaptureDenied, a missing portal ErrNoCapture.
func portalRequest(ctx context.Context, conn *PortalConn, timeout time.Duration, iface, member string,
	build func(token string) (dbus.Signature, []any)) (map[string]dbus.Variant, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	token := newToken()
	expected := dbus.ObjectPath(requestPath + senderPath(conn.UniqueName()) + "/" + token)
	// Subscribe before calling, so that the Response cannot be missed.
	sub, err := conn.Subscribe(ctx, dbus.MatchRule{
		Sender: portalDest, Interface: requestIf, Member: "Response",
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ptypes.ErrNoCapture, err)
	}
	defer sub.Close()
	sig, args := build(token)
	reply, err := conn.Call(ctx, portalDest, portalPath, iface, member, sig, args...)
	if err != nil {
		return nil, portalErr(member, err)
	}
	handle := expected
	if reply.Signature == "o" && len(reply.Body) == 1 {
		if p, ok := reply.Body[0].(dbus.ObjectPath); ok {
			handle = p
		}
	}
	for {
		select {
		case m, ok := <-sub.C():
			if !ok {
				return nil, fmt.Errorf("%w: bus connection closed", ptypes.ErrNoCapture)
			}
			if m.Path != handle && m.Path != expected {
				continue
			}
			if m.Signature != "ua{sv}" || len(m.Body) != 2 {
				return nil, fmt.Errorf("%w: malformed %s response", ptypes.ErrNoCapture, member)
			}
			code, _ := m.Body[0].(uint32)
			switch code {
			case 0:
				return variantMap(m.Body[1]), nil
			case 1:
				return nil, fmt.Errorf("%w: %s cancelled by the user", ptypes.ErrCaptureDenied, member)
			default:
				return nil, fmt.Errorf("%w: %s refused (response %d)", ptypes.ErrCaptureDenied, member, code)
			}
		case <-ctx.Done():
			// Dismiss the dialog/request; best effort.
			cctx, ccancel := context.WithTimeout(context.Background(), time.Second)
			conn.Call(cctx, portalDest, handle, requestIf, "Close", "")
			ccancel()
			if member == "Start" || member == "AccessCamera" {
				return nil, fmt.Errorf("%w: %s: %v", ptypes.ErrCaptureDenied, member, ctx.Err())
			}
			return nil, fmt.Errorf("%w: %s: %v", ptypes.ErrNoCapture, member, ctx.Err())
		}
	}
}

// portalErr maps a failed call: a portal (or interface) that does not
// exist is ErrNoCapture, an access error ErrCaptureDenied.
func portalErr(member string, err error) error {
	var de *dbus.Error
	if errors.As(err, &de) && strings.Contains(de.Name, "AccessDenied") {
		return fmt.Errorf("%w: %s: %v", ptypes.ErrCaptureDenied, member, err)
	}
	return fmt.Errorf("%w: %s: %v", ptypes.ErrNoCapture, member, err)
}

// variantMap converts a decoded a{sv} to a map.
func variantMap(v any) map[string]dbus.Variant {
	out := map[string]dbus.Variant{}
	entries, _ := v.([]dbus.DictEntry)
	for _, e := range entries {
		k, ok1 := e.Key.(string)
		val, ok2 := e.Value.(dbus.Variant)
		if ok1 && ok2 {
			out[k] = val
		}
	}
	return out
}

func variantString(v dbus.Variant) (string, bool) {
	switch s := unwrap(v).(type) {
	case string:
		return s, true
	case dbus.ObjectPath:
		return string(s), true
	}
	return "", false
}

// parseStreams decodes the Start results' a(ua{sv}) streams.
func parseStreams(v dbus.Variant) []ScreenCastStream {
	list, _ := unwrap(v).([]any)
	var out []ScreenCastStream
	for _, e := range list {
		if len(out) >= maxStreams {
			break
		}
		st, ok := e.(dbus.Struct)
		if !ok || len(st) != 2 {
			continue
		}
		node, ok := st[0].(uint32)
		if !ok {
			continue
		}
		s := ScreenCastStream{NodeID: node}
		props := variantMap(st[1])
		if w, h, ok := intPair(props["size"]); ok && w > 0 && h > 0 && w <= ptypes.MaxVideoDimension && h <= ptypes.MaxVideoDimension {
			s.Width, s.Height = w, h
		}
		if x, y, ok := intPair(props["position"]); ok {
			s.X, s.Y = x, y
		}
		if t, ok := unwrap(props["source_type"]).(uint32); ok {
			s.SourceType = t
		}
		out = append(out, s)
	}
	return out
}

// intPair reads an (ii) struct.
func intPair(v dbus.Variant) (int, int, bool) {
	st, ok := unwrap(v).(dbus.Struct)
	if !ok || len(st) != 2 {
		return 0, 0, false
	}
	a, ok1 := st[0].(int32)
	b, ok2 := st[1].(int32)
	return int(a), int(b), ok1 && ok2
}
