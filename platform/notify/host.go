package notify

import (
	"context"

	"browser/internal/brand"
	"browser/platform/internal/hostsvc"
)

// hostBackend returns the notifications of a window backend that is
// the gateway to the system (the Android app's shell), nil without one.
func hostBackend() Backend {
	h := hostsvc.Get()
	if h == nil || h.Notifier == nil {
		return nil
	}
	return hostNotifier{h.Notifier}
}

type hostNotifier struct{ n hostsvc.Notifier }

func (h hostNotifier) Show(ctx context.Context, n Notification, events func(Event)) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var cb func(int)
	if events != nil {
		cb = func(code int) {
			switch code {
			case hostsvc.NotifyClicked:
				events(Clicked)
			case hostsvc.NotifyClosed:
				events(Closed)
			case hostsvc.NotifyFailed:
				events(Failed)
			}
		}
	}
	title := n.Title
	if title == "" {
		title = brand.Name
	}
	return h.n.Notify(clip(title, 1000), clip(n.Body, 4000), clip(n.Source, 300), n.Silent, cb)
}
