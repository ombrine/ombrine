//go:build unix

package agent

import "syscall"

// uploadNonblock prevents opening a FIFO inside the upload directory from
// blocking the MCP tool call indefinitely.
const uploadNonblock = syscall.O_NONBLOCK
