package hwtest

import "syscall"

// underWine reports whether the test runs under Wine (used to relax the
// encoder checks: Wine's MF encoder wraps x264, not the Microsoft one).
func underWine() bool {
	return syscall.NewLazyDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil
}
