//go:build !(js && wasm)

package netload

import "syscall"

// oNonblock is added to file: opens (see fetchFile).
const oNonblock = syscall.O_NONBLOCK
