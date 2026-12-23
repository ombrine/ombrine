//go:build unix && !darwin && !linux

package shell

// MarkFromWeb tags a downloaded file as coming from the internet, best
// effort. On this system there is no standard mechanism: it only
// validates path and returns nil.
func MarkFromWeb(path, sourceURL, referrerURL string) error {
	return checkPath(path)
}
