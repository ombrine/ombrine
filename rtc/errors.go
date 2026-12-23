package rtc

import "errors"

// Error sentinels shared by the rtc packages; packages wrap them
// (fmt.Errorf("sctp: ...: %w", rtc.ErrTooLarge)) so errors.Is works across
// the stack.
var (
	// ErrBudget: a resource cap of Limits/Budget was reached.
	ErrBudget = errors.New("rtc: resource budget exceeded")
	// ErrClosed: the object was closed.
	ErrClosed = errors.New("rtc: closed")
	// ErrPolicy: refused by the network or permission policy.
	ErrPolicy = errors.New("rtc: refused by policy")
	// ErrTooLarge: an input exceeds a size limit.
	ErrTooLarge = errors.New("rtc: too large")
	// ErrCorrupt: malformed input from the network or the page.
	ErrCorrupt = errors.New("rtc: malformed input")
	// ErrUnsupported: a valid feature we do not implement (yet).
	ErrUnsupported = errors.New("rtc: unsupported")
)
