package vnet

import (
	"errors"
	"net"
	"os"

	"browser/rtc"
)

// Errors returned by vnet sockets and dials.
var (
	ErrAddrInUse     = errors.New("vnet: address already in use")
	ErrAddrNotAvail  = errors.New("vnet: cannot assign requested address")
	ErrConnRefused   = errors.New("vnet: connection refused")
	ErrNoRoute       = errors.New("vnet: no route to host")
	ErrConnReset     = errors.New("vnet: connection reset by peer")
	ErrTopology      = errors.New("vnet: invalid topology")
	ErrTooManyPorts  = errors.New("vnet: no free port")
	errInvalidTarget = errors.New("vnet: invalid destination")
)

// closedError matches both rtc.ErrClosed and net.ErrClosed with errors.Is.
type closedError struct{}

func (closedError) Error() string { return "vnet: use of closed connection" }
func (closedError) Is(target error) bool {
	return target == rtc.ErrClosed || target == net.ErrClosed
}

var errClosed error = closedError{}

// timeoutError is returned when a virtual-time deadline passed.
type timeoutError struct{}

func (timeoutError) Error() string   { return "vnet: i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }
func (timeoutError) Is(target error) bool {
	return target == os.ErrDeadlineExceeded
}

var errTimeout error = timeoutError{}
