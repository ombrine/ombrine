package download

import (
	"errors"
	"io"
	"os"
)

// copyNoReplace moves tmp to target without ever replacing a file at
// target: it creates target exclusively (O_EXCL: an existing name or
// symlink fails with an error matching os.ErrExist), copies tmp into it,
// syncs it and then removes tmp. It is the fallback of moveNoReplace where
// the platform has no atomic no-replace rename (or the file system refuses
// it); a failure after the exclusive create removes the partial target,
// which this call created and so owns.
func copyNoReplace(tmp, target string) (err error) {
	src, err := os.Open(tmp)
	if err != nil {
		return err
	}
	defer src.Close()
	fi, err := src.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL|oNoFollow, fi.Mode().Perm())
	if err != nil {
		return err
	}
	defer func() {
		if cerr := dst.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(target)
		}
	}()
	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	src.Close()
	os.Remove(tmp)
	return nil
}
