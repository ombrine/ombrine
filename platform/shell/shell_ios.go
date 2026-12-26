//go:build ios

package shell

import "browser/platform/internal/hostsvc"

// ShowInFolder is unsupported on iOS.
func ShowInFolder(path string) error { return ErrUnsupported }

// OpenFile delegates to the iOS shell when connected.
func OpenFile(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	if err := checkOpenableDarwin(path); err != nil {
		return err
	}
	if h := hostsvc.Get(); h != nil && h.Opener != nil {
		return h.Opener.OpenFile(path)
	}
	return ErrUnsupported
}

// MarkFromWeb is a no-op on iOS (files live inside the app sandbox).
func MarkFromWeb(path, sourceURL, referrerURL string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	return nil
}
