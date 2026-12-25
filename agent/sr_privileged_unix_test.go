//go:build unix

package agent

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// TestSRPrivilegedUploadRefusesFIFOWithoutBlocking verifies that readUploads
// opens with O_NONBLOCK and immediately rejects a FIFO inside the upload
// directory instead of blocking indefinitely waiting for a writer.
func TestSRPrivilegedUploadRefusesFIFOWithoutBlocking(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("Mkfifo: %v", err)
	}
	c := &Controller{cfg: ControllerConfig{UploadDir: dir}}
	done := make(chan error, 1)
	go func() {
		_, err := c.readUploads([]string{"pipe"})
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("readUploads on FIFO succeeded, want error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("readUploads blocked on FIFO instead of failing immediately")
	}
}
