package darwin

import "testing"

func TestIsBundledExecutable(t *testing.T) {
	for exe, want := range map[string]bool{
		"/Applications/Ombrine.app/Contents/MacOS/Ombrine": true,
		"/Users/a/x.app/Contents/MacOS/browser":            true,
		"/Users/a/go/bin/browser":                          false,
		"/tmp/go-build123/b001/exe/browser":                false,
		"/x.app/Contents/MacOS/sub/helper":                 false,
		".app/Contents/MacOS/x":                            false,
		"":                                                 false,
	} {
		if got := isBundledExecutable(exe); got != want {
			t.Errorf("%q: %v, want %v", exe, got, want)
		}
	}
}
