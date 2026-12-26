//go:build darwin && !ios

package notify

import (
	"context"
	"os"
	"strconv"
	"sync"
	"sync/atomic"

	"browser/platform/darwin"
)

// macOS: UNUserNotificationCenter through platform/darwin (app bundles
// only; an unbundled binary gets ErrUnavailable from Show and the
// browser's own toast).

func system() Backend {
	if os.Getenv("BROWSER_NOTIFY") == "none" {
		return nil
	}
	return &unBackend{}
}

type unBackend struct{ next atomic.Uint64 }

// Show implements Backend.
func (b *unBackend) Show(ctx context.Context, n Notification, events func(Event)) (func(), error) {
	id := "bg-" + strconv.Itoa(os.Getpid()) + "-" + strconv.FormatUint(b.next.Add(1), 10)
	var closed atomic.Bool
	onEvent := func(clicked bool) {
		if closed.Load() {
			return
		}
		if clicked {
			events(Clicked)
			return
		}
		closed.Store(true)
		events(Closed)
	}
	type res struct{ err error }
	ch := make(chan res, 1)
	go func() {
		ch <- res{darwin.ShowNotification(id, clip(n.Title, 1000), clip(n.Source, 300), clip(n.Body, 4000), n.Silent, onEvent)}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			return nil, ErrUnavailable
		}
	case <-ctx.Done():
		closed.Store(true)
		go func() {
			if r := <-ch; r.err == nil {
				darwin.RemoveNotification(id)
			}
		}()
		return nil, ctx.Err()
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			closed.Store(true)
			go darwin.RemoveNotification(id)
		})
	}, nil
}
