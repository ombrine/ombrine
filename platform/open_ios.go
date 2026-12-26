//go:build ios

package platform

import (
	"errors"

	"browser/internal/iosenv"
	"browser/platform/android"
)

// Open attaches to the iOS Swift shell over the socketpair fd registered
// by OmbrineStart (cmd/browser/ios.go).
func Open(title string, w, h int) (Window, error) {
	return OpenWith(title, w, h, OpenOptions{})
}

// OpenWith attaches to the iOS Swift shell; placement options are
// ignored because the iOS app owns the full screen.
func OpenWith(title string, w, h int, o OpenOptions) (Window, error) {
	fd, ok := iosenv.TakeStartFD()
	if !ok {
		return nil, errors.New("platform: no iOS shell socket fd (OmbrineStart not called)")
	}
	return android.OpenFD(fd, android.OpenOptions{
		InProcess:    true,
		CacheDir:     iosenv.CacheDir(),
		Languages:    iosenv.Locales,
		OnLocales:    iosenv.SetLocales,
		OnNetwork:    func(string, string, bool) { iosenv.NotifyNetworkChange() },
		KeyringName:  "iOS Keychain",
		InitialScale: iosenv.Scale(),
	})
}
