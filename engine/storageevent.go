package engine

import (
	"browser/profile"
	"browser/webapi"
)

// WatchStorage implements webapi.StorageEventHost (the storage event).
// A document's Web Storage area (host.Storage) is a *profile.Storage
// shared by every document of its storage key: the profile's
// localStorage area of the partition (every tab and frame of the
// profile; private windows and containers have profiles of their own,
// hence areas of their own), or a page memory area (sessionStorage: the
// frames of one tab; localStorage without a profile). Its subscriptions
// carry each change to the other documents; webapi queues the event on
// the target window's loop, skipping frozen (back/forward cached)
// documents and capping the queue.
func (h webHost) WatchStorage(session bool, deliver func(webapi.StorageChange)) (publish func(webapi.StorageChange), cancel func(), ok bool) {
	area, _ := h.host.Storage(session).(*profile.Storage)
	if area == nil {
		return nil, nil, false
	}
	sub := area.Subscribe(func(c profile.StorageChange) { deliver(webapi.StorageChange(c)) })
	return func(c webapi.StorageChange) { sub.Publish(profile.StorageChange(c)) }, sub.Cancel, true
}
