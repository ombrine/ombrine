// Package swstore is the persistent store of Service Worker registrations
// (Service Workers spec section 3.4 "registration" and its script
// resource map) for one storage bucket: the registrations of one origin
// in one partition, their active and waiting worker versions and the
// script resources of each version (main script plus imported scripts or
// module graph) with the response headers kept for them. The live
// registry and the JavaScript bindings (webapi) drive it; it knows
// nothing about JS values or running workers.
//
// # Model
//
// A Store holds at most MaxRegistrations registrations, one per scope
// URL. A registration references up to two versions (active, waiting);
// installing workers are not persisted. A version is immutable once
// stored: Put writes the versions whose ID is 0 and keeps the others as
// they are stored, and versions that no registration references any more
// are deleted in the same transaction. Metadata (everything but the
// script bodies) is indexed in memory, so List is cheap; bodies are read
// by LoadResources.
//
// # Storage
//
// Everything lives in one package kv store (append-only log of
// CRC-checked commit records, compacted by rewriting a temporary file,
// fsync and rename; see profile/idb/kv): <bucket>/serviceworkers.kv, or
// memory for private profiles. The keyspace:
//
//	0x00                                   header: "BGSW" 0x01 uvarint(nextVersionID)
//	0x01 scope                             registration (see encodeReg)
//	0x02 versionID(8B BE)                  version metadata (see encodeVersion)
//	0x03 versionID(8B BE) index(4B BE)     body of resource index (absent when empty)
//
// Every operation is one kv transaction, so a crash leaves either the old
// or the new state. Loading validates everything: undecodable records,
// URLs that are not absolute http(s) URLs, entries over the limits,
// versions referenced by no registration, registrations whose versions
// are missing or broken, bodies whose length does not match their
// version's record, and unknown keys are deleted (repair); a corrupt
// header resets the store. Decoders check every length against the
// remaining input before allocating.
//
// # Limits
//
// Registrations per store, resources per version, the size of a body,
// of a version (bodies and headers), of URLs and header values, the
// headers per resource, the encoded metadata of a version and the
// metadata held in memory are bounded (see the constants); breaking a
// limit is a QuotaExceededError (TypeError for malformed input). Usage
// after a write must stay within Options.Quota.
//
// # Concurrency
//
// A Store is goroutine-safe; operations are synchronous and serialized
// by one mutex. Quota, OnChange, OnAccess and Subscribe callbacks are
// called with no lock held, on the goroutine of the operation that
// caused them.
package swstore
