//go:build !js

package main

import (
	"net"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestSRPrivilegedInstanceConcurrencyCap verifies that listenInstance bounds
// concurrent handoff handler goroutines instead of spawning unbounded ones.
func TestSRPrivilegedInstanceConcurrencyCap(t *testing.T) {
	if !handoffSupported() {
		t.Skip("no hand-off on this platform")
	}
	dir := shortTempDir(t)
	block := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(block) }) }
	var active, peak atomic.Int32
	srv := listenInstance(dir, func(urls []string) bool {
		n := active.Add(1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
		<-block
		active.Add(-1)
		return true
	})
	if srv == nil {
		t.Fatal("listenInstance failed")
	}
	defer func() {
		unblock()
		srv.close()
	}()

	sock := filepath.Join(dir, instanceSocket)
	const total = 24
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := net.DialTimeout("unix", sock, time.Second)
			if err != nil {
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(400 * time.Millisecond))
			_, _ = c.Write([]byte(`{"v":1,"urls":["https://a.example/"]}` + "\n"))
			buf := make([]byte, 16)
			_, _ = c.Read(buf)
		}()
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for peak.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	p := peak.Load()
	if p == 0 {
		t.Fatal("no handoff handlers ran; expected at least 1")
	}
	if p > 8 {
		t.Fatalf("concurrent handoff handlers peaked at %d, want <= 8", p)
	}
	unblock()
	wg.Wait()
}
