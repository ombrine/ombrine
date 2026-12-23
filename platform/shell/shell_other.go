//go:build !unix && !windows

package shell

// ShowInFolder is not supported on this platform.
func ShowInFolder(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	return ErrUnsupported
}

// OpenFile is not supported on this platform.
func OpenFile(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	return ErrUnsupported
}

// MarkFromWeb is not supported on this platform.
func MarkFromWeb(path, sourceURL, referrerURL string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	return ErrUnsupported
}
