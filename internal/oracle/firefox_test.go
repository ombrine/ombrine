//go:build linux

package oracle

import "testing"

func TestFirefoxExceptionFilter(t *testing.T) {
	for _, s := range []string{"ReferenceError: x is not defined", "SyntaxError: expected expression, got ';'",
		"uncaught exception: plain string", "Error: fixture rejection", "NotAllowedError: denied", "DOMException"} {
		if !ffExceptionRe.MatchString(s) {
			t.Errorf("%q not recognized as an exception", s)
		}
	}
	for _, s := range []string{"Security Error: Content at http://x may not load data", "downloadable font: download failed",
		"The resource from “x” was blocked due to MIME type", "noise 1"} {
		if ffExceptionRe.MatchString(s) {
			t.Errorf("%q taken for an exception", s)
		}
	}
}
