// Package cachestore is the backend of the Cache API (CacheStorage and
// Cache, Service Workers spec section 5.4) for one storage bucket: the
// named caches of one origin in one partition, their request/response
// entries and the bodies. The JavaScript bindings (webapi/cachestorage.go)
// drive it; it knows nothing about JS values.
//
// # Model
//
// A Storage holds caches in creation order. A cache holds entries in
// insertion order; like Chromium, a cache keeps at most one entry per
// request URL (the fragment removed): Put replaces every entry of the
// same URL whatever its Vary header, and Match then applies the Vary
// check (unless IgnoreVary) to the stored request's headers. Only GET
// requests are stored. Opaque responses get a random padding (Chromium's
// range, 0..14431 KiB) that counts toward usage and quota so their real
// size does not leak through navigator.storage.estimate(). A deleted
// cache that script still holds keeps working until its last release
// (Retain, ReleaseCache), like Chromium's.
//
// # Storage
//
// Everything lives in one package kv store (append-only log of
// CRC-checked commit records, compacted by rewriting a temporary file,
// fsync and rename; see profile/idb/kv): <bucket>/caches.kv, or memory
// for private profiles. The keyspace:
//
//	0x00                                 header: "BGCS" 0x01 uvarint(nextID) uvarint(nextSeq)
//	0x01 cacheID(8B BE)                  cache: 0x01 uvarint(len) name
//	0x02 cacheID(8B BE) seq(8B BE)       entry metadata (see encodeMeta)
//	0x03 cacheID(8B BE) seq(8B BE)       body bytes (absent for empty bodies)
//
// Every operation is one kv transaction, so a crash leaves either the old
// or the new state. Bodies are not kept in memory for disk stores: the kv
// index holds only their file offsets; the in-memory index holds, per
// entry, its sequence number, URL and accounted size. Loading validates
// every record: undecodable or orphaned records are deleted, limits are
// re-applied, and a corrupt header resets the store.
//
// # Limits
//
// Caches per storage, entries per cache and per storage, cache name,
// URL, header and metadata sizes, body size, the bytes of one batch and
// of a result, and the bytes waiting in the queue are all bounded (see
// the constants); breaking a limit is a QuotaExceededError (TypeError
// for malformed input). Usage is checked against Options.Quota before
// each write.
//
// # Concurrency
//
// A Storage is shared by every agent (window, worker) of its bucket and
// is goroutine-safe. Operations are synchronous; Run queues a function on
// the storage's own goroutine, which runs queued functions one at a time
// in order, so the operations of all agents of a bucket are serialized
// like Chromium's per-cache scheduler. Quota, OnChange and OnAccess are
// called with no lock held.
package cachestore
