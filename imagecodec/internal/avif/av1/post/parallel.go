package post

import (
	"sync"
	"sync/atomic"
)

// workerCount is the number of goroutines forEach uses for n jobs.
func workerCount(threads, n int) int {
	if threads <= 1 || n <= 1 {
		return 1
	}
	return min(threads, n)
}

// forEach runs fn(w, i) for every i in [0, n) on workerCount(threads, n)
// goroutines; w (0 .. workers-1) identifies the goroutine so that fn can
// use per-worker scratch state. Jobs are handed out in increasing order.
// A panic in a worker is re-raised on the calling goroutine after all
// workers have stopped.
func forEach(threads, n int, fn func(w, i int)) {
	k := workerCount(threads, n)
	if k == 1 {
		for i := 0; i < n; i++ {
			fn(0, i)
		}
		return
	}
	var next atomic.Int32
	var wg sync.WaitGroup
	var mu sync.Mutex
	var perr any
	for w := 0; w < k; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					mu.Lock()
					if perr == nil {
						perr = r
					}
					mu.Unlock()
					next.Store(int32(n)) // stop handing out jobs
				}
			}()
			for {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				fn(w, i)
			}
		}(w)
	}
	wg.Wait()
	if perr != nil {
		panic(perr)
	}
}
