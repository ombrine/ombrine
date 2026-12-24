//go:build !linux || android || nogpu

package gles

import "browser/platform/gpu/proto"

// Server is the GPU renderer. Without GPU support it cannot be created.
type Server struct{}

// Init reports ErrUnsupported: no GPU renderer in this build.
func Init(o InitOptions) (*Server, *proto.Ready, error) { return nil, nil, ErrUnsupported }

// Warm reports ErrUnsupported.
func (s *Server) Warm() error { return ErrUnsupported }

// Serve reports ErrUnsupported.
func (s *Server) Serve(sock int, shm []byte, uploadSize, downloadSize uint32, o ServeOptions) error {
	return ErrUnsupported
}
