// Package idb is the IndexedDB backend: the databases of one storage
// bucket (one origin in one partition), their schemas and records, the
// connection queue and versionchange protocol, and transaction
// scheduling. The JavaScript bindings (webapi/idb*.go) drive it; it knows
// nothing about JS values, which reach it as opaque bytes plus a Codec
// that extracts and injects keys.
//
// # Storage
//
// Each database is one ordered key-value store (package kv: an
// append-only log of CRC-checked commit records, compacted by rewriting
// to a temporary file, fsync and rename; the index is rebuilt in memory
// on open and a torn or corrupt tail is ignored). Files are
// <Options.Dir>/<hex sha256(name)[:32]>.idb (0600, directory 0700); an
// empty Dir keeps everything in memory (private profiles). The keyspace
// of a database:
//
//	0x00                               schema (JSON: name, version, stores, indexes)
//	0x01 storeID(8B BE)                key generator (float64 bits)
//	0x02 storeID encodedKey            record value
//	0x03 indexID encodedIndexKey encodedPrimaryKey   (empty value)
//
// Keys are encoded so that bytewise order is IndexedDB key order (number
// < date < string < binary < array): a type tag, then sign-flipped
// float64 bits for numbers and dates, escaped UTF-16BE code units for
// strings, escaped bytes for binaries, and the encoded members of arrays,
// each self-delimiting, with a terminator (see Key.Encode). Key ranges
// become byte ranges. Decoding is depth- and size-bounded.
//
// # Transactions
//
// A Txn writes through to the store with an undo log; Commit appends one
// log record (fsync when durability is "strict" or for versionchange),
// Abort rolls back. Isolation comes from the scheduler: transactions
// start in creation order unless they overlap an earlier unfinished
// transaction whose mode is not readonly on both sides; a versionchange
// transaction is exclusive. Quota is checked at commit: a transaction
// that grows the bucket past Options.Quota fails with QuotaExceededError
// (and is rolled back); oversized values or transactions fail the same
// way.
//
// # Concurrency
//
// A Factory is shared by every agent (window, worker) of its bucket and
// is goroutine-safe. Callbacks (RequestCallbacks, ConnCallbacks, a
// transaction's start function) run with no lock held on whatever
// goroutine made progress; agents only post tasks from them.
package idb
