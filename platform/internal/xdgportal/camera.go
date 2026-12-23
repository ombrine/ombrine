package xdgportal

import (
	"context"
	"fmt"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/ptypes"
)

// Camera portal (org.freedesktop.portal.Camera): camera access for
// sandboxed installs. AccessCamera asks the user (once per app; the
// permission store remembers), then OpenPipeWireRemote gives a PipeWire
// connection on which the camera nodes are visible (list them with
// pipewire.ListVideoSources on one remote, consume with pipewire.Consume
// on another: each fd is one connection).

const cameraIf = "org.freedesktop.portal.Camera"

// IsCameraPresent reads the portal's IsCameraPresent property. A missing
// portal gives ptypes.ErrNoCapture.
func IsCameraPresent(ctx context.Context, conn *PortalConn) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultStepTimeout)
	defer cancel()
	v, err := conn.GetProperty(ctx, portalDest, portalPath, cameraIf, "IsCameraPresent")
	if err != nil {
		return false, portalErr("IsCameraPresent", err)
	}
	b, ok := unwrap(v).(bool)
	if !ok {
		return false, fmt.Errorf("%w: IsCameraPresent is not a boolean", ptypes.ErrNoCapture)
	}
	return b, nil
}

// AccessCamera asks for camera access, waiting up to timeout (0: the
// DefaultStartTimeout) for the user's answer. A refusal gives
// ptypes.ErrCaptureDenied.
func AccessCamera(ctx context.Context, conn *PortalConn, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = DefaultStartTimeout
	}
	_, err := portalRequest(ctx, conn, timeout, cameraIf, "AccessCamera", func(tok string) (dbus.Signature, []any) {
		return "a{sv}", []any{map[string]dbus.Variant{"handle_token": dbus.MakeVariant(tok)}}
	})
	return err
}

// OpenCameraPipeWireRemote returns a PipeWire remote fd for the cameras
// (after AccessCamera granted access). The caller owns the fd.
func OpenCameraPipeWireRemote(ctx context.Context, conn *PortalConn) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, DefaultStepTimeout)
	defer cancel()
	fd, err := conn.callFD(ctx, portalDest, portalPath, cameraIf, "OpenPipeWireRemote", "a{sv}", map[string]dbus.Variant{})
	if err != nil {
		return -1, portalErr("OpenPipeWireRemote", err)
	}
	return fd, nil
}
