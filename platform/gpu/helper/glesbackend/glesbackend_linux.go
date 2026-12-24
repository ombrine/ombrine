//go:build linux && !android && !nogpu

package glesbackend

import (
	"browser/platform/gpu/gles"
	"browser/platform/gpu/helper"
	"browser/platform/gpu/proto"
)

func init() { helper.SetBackend(glesBackend) }

// glesBackend adapts platform/gpu/gles (whose option types mirror the
// helper's) to helper.Backend.
func glesBackend(o helper.InitOptions) (helper.Server, *proto.Ready, error) {
	s, r, err := gles.Init(gles.InitOptions{DeviceHint: o.DeviceHint, AllowSoftware: o.AllowSoftware})
	if err != nil {
		return nil, nil, err
	}
	return glesServer{s}, r, nil
}

type glesServer struct{ s *gles.Server }

func (g glesServer) Warm() error { return g.s.Warm() }

func (g glesServer) Serve(sock int, shm []byte, up, down uint32, o helper.ServeOptions) error {
	return g.s.Serve(sock, shm, up, down, gles.ServeOptions{TestMode: o.TestMode, Probe: o.Probe})
}
