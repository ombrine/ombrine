//go:build unix

package vault

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO at the vault path must not block Open.
func TestVaultFIFODoesNotHang(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, FileName), 0o600); err != nil {
		t.Skip(err)
	}
	done := make(chan State, 1)
	go func() {
		st, _ := Open(dir, Options{}).State()
		done <- st
	}()
	select {
	case st := <-done:
		if st != StateBroken {
			t.Fatalf("FIFO: state %v", st)
		}
	case <-time.After(3 * time.Second):
		if f, err := os.OpenFile(filepath.Join(dir, FileName), os.O_WRONLY, 0); err == nil {
			f.Close()
		}
		<-done
		t.Fatal("Open blocked on a FIFO")
	}
}
