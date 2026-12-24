package main

import (
	"fmt"
	"io"
	"os"

	"browser/internal/brand"
)

// warnOut, when set (tests), replaces standard error for warn and warnf.
// os.Stderr is looked up at each call: text mode points it at a pipe
// while the TUI runs.
var warnOut io.Writer

func stderr() io.Writer {
	if warnOut != nil {
		return warnOut
	}
	return os.Stderr
}

// warn writes a message to standard error, prefixed with the program
// name ("ombrine: ..."), with the operands separated by spaces and a
// newline added, as fmt.Println.
func warn(a ...any) {
	fmt.Fprintln(stderr(), append([]any{brand.Program + ":"}, a...)...)
}

// warnf is warn with a format (the caller ends it with \n).
func warnf(format string, a ...any) {
	fmt.Fprintf(stderr(), brand.Program+": "+format, a...)
}
