package glsl

import (
	"fmt"
	"strings"
)

// maxLogMessages bounds the info log.
const maxLogMessages = 64

// bailout is the panic value used to abandon a compile after a fatal
// error (budget exceeded, too many errors, syntax error).
type bailout struct{}

// logger collects info log messages.
type logger struct {
	b      strings.Builder
	errors int
	msgs   int
}

// pos is a source position: source string number and line.
type pos struct {
	file, line int
}

func quoteTok(tok string) string {
	if len(tok) > 64 {
		tok = tok[:64] + "..."
	}
	return tok
}

func (l *logger) add(kind string, p pos, tok, msg string) {
	l.msgs++
	if l.msgs > maxLogMessages {
		return
	}
	fmt.Fprintf(&l.b, "%s: %d:%d: '%s' : %s\n", kind, p.file, p.line, quoteTok(tok), msg)
}

// errorf records an error.
func (l *logger) errorf(p pos, tok, format string, args ...any) {
	l.errors++
	l.add("ERROR", p, tok, fmt.Sprintf(format, args...))
}

// warnf records a warning.
func (l *logger) warnf(p pos, tok, format string, args ...any) {
	l.add("WARNING", p, tok, fmt.Sprintf(format, args...))
}

// fatalf records an error and abandons the compile.
func (l *logger) fatalf(p pos, tok, format string, args ...any) {
	l.errorf(p, tok, format, args...)
	panic(bailout{})
}

// String returns the log with a summary line like ANGLE's.
func (l *logger) String() string {
	s := l.b.String()
	if l.errors > 0 {
		s += fmt.Sprintf("ERROR: %d compilation errors.  No code generated.\n", l.errors)
	}
	return s
}
