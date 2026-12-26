//go:build ios

package main

/*
#include <stdint.h>
typedef const char ombrine_cchar;
*/
import "C"

import "unsafe"

// This file is the sole cgo exception in the repository (iOS only,
// owner decision 2026-12-25): Go cannot link for GOOS=ios without cgo
// and iOS apps cannot spawn a separate Go process. No untrusted web
// input crosses this boundary; only the Swift shell's startup arguments
// and memory notifications do. Build with:
//   go build -buildmode=c-archive -o libombrine.a ./cmd/browser

//export OmbrineStart
func OmbrineStart(fd C.int32_t, dataDir, cacheDir, lang *C.ombrine_cchar, memLimitBytes C.int64_t, scale C.double) C.int32_t {
	return C.int32_t(startIOS(
		int(fd),
		cGoString(dataDir),
		cGoString(cacheDir),
		cGoString(lang),
		int64(memLimitBytes),
		float64(scale),
	))
}

//export OmbrineMemoryWarning
func OmbrineMemoryWarning() {
	iosMemoryWarning()
}

//export OmbrineSetMemLimit
func OmbrineSetMemLimit(memLimitBytes C.int64_t) {
	iosSetMemLimit(int64(memLimitBytes))
}

func cGoString(p *C.ombrine_cchar) string {
	if p == nil {
		return ""
	}
	return C.GoString((*C.char)(unsafe.Pointer(p)))
}
