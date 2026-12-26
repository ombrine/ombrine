package wasm

import (
	"errors"
	"fmt"
)

// CompileError reports a module that failed to decode or validate
// (WebAssembly.CompileError).
type CompileError struct {
	Msg string
}

func (e *CompileError) Error() string { return "CompileError: " + e.Msg }

// LinkError reports an instantiation failure caused by imports
// (WebAssembly.LinkError).
type LinkError struct {
	Msg string
}

func (e *LinkError) Error() string { return "LinkError: " + e.Msg }

// TrapCode identifies the cause of a trap.
type TrapCode uint8

// Trap codes.
const (
	TrapUnreachable TrapCode = iota + 1
	TrapMemoryOutOfBounds
	TrapTableOutOfBounds
	TrapIndirectCallNull
	TrapIndirectCallType
	TrapIntegerDivideByZero
	TrapIntegerOverflow
	TrapInvalidConversion
	TrapUndefinedElement
	TrapUninitializedElement
	TrapNullReference
	TrapDataSegmentDropped
	TrapElemSegmentDropped
	TrapTooComplex
	TrapUnalignedAtomic
	// TrapWaitUnshared: memory.atomic.wait on a non-shared memory, or in
	// an agent that cannot block (Config.Agent nil or a window's main
	// thread); V8 raises the same RuntimeError for both.
	TrapWaitUnshared
	// TrapInterrupted: the instance was running when an earlier call was
	// aborted by Config.Poll (stop-script, time limit), so its memory and
	// globals may be mid-update; every later call fails with this trap.
	TrapInterrupted
	// TrapNullDeref: call_ref, ref.as_non_null, throw_ref, struct and
	// array access on a null reference.
	TrapNullDeref
	TrapCastFailure
	TrapArrayOutOfBounds
	TrapArrayTooLarge
	TrapRemainderByZero
	TrapDivideUnrepresentable
	TrapDataSegmentOutOfBounds
	TrapElemSegmentOutOfBounds
	TrapRethrowNull
	trapCount
)

var trapMessages = [...]string{
	TrapUnreachable:            "unreachable",
	TrapMemoryOutOfBounds:      "memory access out of bounds",
	TrapTableOutOfBounds:       "table index is out of bounds",
	TrapIndirectCallNull:       "null function",
	TrapIndirectCallType:       "function signature mismatch",
	TrapIntegerDivideByZero:    "divide by zero",
	TrapIntegerOverflow:        "float unrepresentable in integer range",
	TrapInvalidConversion:      "float unrepresentable in integer range",
	TrapUndefinedElement:       "undefined element",
	TrapUninitializedElement:   "uninitialized element",
	TrapNullReference:          "null reference",
	TrapDataSegmentDropped:     "data segment dropped",
	TrapElemSegmentDropped:     "element segment dropped",
	TrapTooComplex:             "function too large to run",
	TrapUnalignedAtomic:        "unaligned atomic",
	TrapWaitUnshared:           "Atomics.wait cannot be called in this context",
	TrapInterrupted:            "instance is unusable: an earlier call into it was interrupted",
	TrapNullDeref:              "dereferencing a null pointer",
	TrapCastFailure:            "illegal cast",
	TrapArrayOutOfBounds:       "array element access out of bounds",
	TrapArrayTooLarge:          "requested new array is too large",
	TrapRemainderByZero:        "remainder by zero",
	TrapDivideUnrepresentable:  "divide result unrepresentable",
	TrapDataSegmentOutOfBounds: "data segment out of bounds",
	TrapElemSegmentOutOfBounds: "element segment out of bounds",
	TrapRethrowNull:            "rethrowing null value",
}

// Trap is a WebAssembly trap (WebAssembly.RuntimeError).
type Trap struct {
	Code TrapCode
	Msg  string
}

func (t *Trap) Error() string {
	if t.Msg != "" {
		return "RuntimeError: " + t.Msg
	}
	return "RuntimeError: trap"
}

func newTrap(c TrapCode) *Trap {
	msg := ""
	if int(c) < len(trapMessages) {
		msg = trapMessages[c]
	}
	return &Trap{Code: c, Msg: msg}
}

// Preallocated traps returned by the interpreter (callers must not modify
// them).
var traps [trapCount]*Trap

func init() {
	for c := TrapUnreachable; c < trapCount; c++ {
		traps[c] = newTrap(c)
	}
}

func trap(c TrapCode) error { return traps[c] }

// ErrStackOverflow is returned when the call stack limit is reached (JS:
// RangeError "Maximum call stack size exceeded").
var ErrStackOverflow = errors.New("RangeError: Maximum call stack size exceeded")

// ErrMemoryLimit is returned when creating a memory or table would exceed a
// configured resource limit (JS: RangeError).
var ErrMemoryLimit = errors.New("RangeError: WebAssembly memory limit exceeded")

// ErrInternal wraps an internal engine failure (a recovered Go panic). It is
// a bug; the engine reports it instead of crashing the process.
type ErrInternal struct {
	Panic any
}

func (e *ErrInternal) Error() string { return fmt.Sprintf("wasm: internal error: %v", e.Panic) }

// IsTrap reports whether err is a Trap.
func IsTrap(err error) bool {
	var t *Trap
	return errors.As(err, &t)
}

var (
	errHostResults = errors.New("TypeError: host function returned results of the wrong number or type")
	errArgCount    = errors.New("TypeError: wrong number of arguments")
	errArgType     = errors.New("TypeError: argument type mismatch")
)
