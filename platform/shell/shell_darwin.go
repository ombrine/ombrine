//go:build darwin

package shell

import (
	"errors"
	"time"

	"browser/platform/darwin"
)

// ShowInFolder reveals path in Finder (NSWorkspace
// activateFileViewerSelectingURLs:).
func ShowInFolder(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	return withTimeout(func() error { return darwin.RevealInFinder(path) })
}

// OpenFile opens path with its default application through
// LaunchServices, which applies Gatekeeper to quarantined files.
// Application bundles and launcher types (.app, .command, .terminal,
// .fileloc...) are refused as defence in depth.
func OpenFile(path string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	if err := checkOpenableDarwin(path); err != nil {
		return err
	}
	return withTimeout(func() error { return darwin.OpenWithDefaultApp(path) })
}

// MarkFromWeb sets the com.apple.quarantine attribute, best effort.
// sourceURL and referrerURL may be "" (private mode); they are not
// stored in the attribute.
func MarkFromWeb(path, sourceURL, referrerURL string) error {
	if err := checkPath(path); err != nil {
		return err
	}
	return withTimeout(func() error { return darwin.SetQuarantine(path, sourceURL) })
}

// withTimeout runs fn in a goroutine and waits at most callTimeout; on
// timeout fn finishes on its own.
func withTimeout(fn func() error) error {
	done := make(chan error, 1)
	go func() { done <- fn() }()
	t := time.NewTimer(callTimeout)
	defer t.Stop()
	select {
	case err := <-done:
		return err
	case <-t.C:
		return errors.New("shell: timed out")
	}
}
