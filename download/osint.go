package download

import (
	"browser/platform/shell"
	"browser/profile"
)

// OS integration (platform/shell): nothing downloaded is ever executed
// by the browser.

func markFromWeb(path, src, ref string) error { return shell.MarkFromWeb(path, src, ref) }
func showInFolder(path string) error          { return shell.ShowInFolder(path) }
func openFile(path string) error              { return shell.OpenFile(path) }
func diskFree(dir string) (int64, bool)       { return profile.DiskFree(dir) }
