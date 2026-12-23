//go:build linux

package shell

import (
	"errors"
	"syscall"
)

// maxXattrURL bounds each URL stored in an extended attribute.
const maxXattrURL = 2048

// MarkFromWeb tags a downloaded file as coming from the internet, best
// effort: it sets the freedesktop user.xdg.origin.url and
// user.xdg.referrer.url extended attributes (as Chromium does) when the
// URLs are non-empty. File systems without user xattrs are not an error.
// In private mode pass empty URLs: nothing is recorded.
func MarkFromWeb(path, sourceURL, referrerURL string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	if err := setURLXattr(path, "user.xdg.origin.url", sourceURL); err != nil {
		return err
	}
	return setURLXattr(path, "user.xdg.referrer.url", referrerURL)
}

func setURLXattr(path, name, u string) error {
	u = sanitizeURL(u, maxXattrURL)
	if u == "" {
		return nil
	}
	var err error
	for {
		err = syscall.Setxattr(path, name, []byte(u), 0)
		if err != syscall.EINTR {
			break
		}
	}
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.ENOTSUP), errors.Is(err, syscall.EOPNOTSUPP),
		errors.Is(err, syscall.E2BIG), errors.Is(err, syscall.ENOSPC),
		errors.Is(err, syscall.ERANGE), errors.Is(err, syscall.EPERM):
		return nil // no (room for) user xattrs here: best effort
	}
	return &pathError{op: "setxattr", path: path, err: err}
}
