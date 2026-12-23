//go:build !linux

package pipewire

import (
	"time"

	"browser/platform/internal/ptypes"
)

// PipeWire capture is Linux-only (memfd, eventfd, epoll); elsewhere the
// entry points report ErrNoCapture and close fd.

// Options tune ConsumeWith (see the Linux implementation).
type Options struct {
	NegotiateTimeout time.Duration
	LinkFallback     time.Duration
	Props            map[string]string
}

func Consume(fd int, nodeID uint32, want ptypes.VideoFormat) (ptypes.VideoCapture, error) {
	return ConsumeWith(fd, nodeID, want, Options{})
}

func ConsumeWith(fd int, nodeID uint32, want ptypes.VideoFormat, o Options) (ptypes.VideoCapture, error) {
	closeFd(fd)
	return nil, ptypes.ErrNoCapture
}

func ListVideoSources(fd int) ([]Source, error) {
	closeFd(fd)
	return nil, ptypes.ErrNoCapture
}
