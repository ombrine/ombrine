//go:build darwin && !ios

package darwin

import (
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/ebitengine/purego"
)

// TestWithPoolStaysOnThread: a goroutine that blocks inside withPool (as
// KeychainGet does in SecItemCopyMatching) must pop its autorelease pool
// on the thread that pushed it. Dogfood: an unlocked withPool crashed in
// objc_autoreleasePoolPop when saving a password.
func TestWithPoolStaysOnThread(t *testing.T) {
	mustLoad(t)
	h, err := purego.Dlopen(libSystem, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		t.Fatal(err)
	}
	var pthreadSelf func() uintptr
	purego.RegisterLibFunc(&pthreadSelf, h, "pthread_self")

	// Keep every P busy so that a parked goroutine is likely to resume
	// on another thread if it is not locked.
	stop := make(chan struct{})
	var busy sync.WaitGroup
	for i := 0; i < runtime.GOMAXPROCS(0)*2; i++ {
		busy.Add(1)
		go func() {
			defer busy.Done()
			for {
				select {
				case <-stop:
					return
				default:
					runtime.Gosched()
				}
			}
		}()
	}
	defer func() { close(stop); busy.Wait() }()

	var wg sync.WaitGroup
	moved := make(chan int, 64)
	for g := 0; g < 16; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			withPool(func() {
				before := pthreadSelf()
				_ = nsString("pooled") // an autoreleased object in this pool
				for i := 0; i < 20; i++ {
					time.Sleep(200 * time.Microsecond)
					runtime.Gosched()
				}
				if pthreadSelf() != before {
					moved <- 1
				}
			})
		}()
	}
	wg.Wait()
	if n := len(moved); n > 0 {
		t.Fatalf("%d goroutines changed OS thread inside withPool", n)
	}
}
