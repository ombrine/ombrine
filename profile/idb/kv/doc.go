// Package kv is a crash-safe ordered key-value store: an append-only log
// file replayed into an in-memory B-tree on open. It backs IndexedDB.
//
// # Model
//
// Keys are byte strings ordered by bytes.Compare. Writes go through
// transactions (Txn) that use an undo log: every Put/Delete/DeleteRange is
// applied to the in-memory index at once (so reads see uncommitted data;
// the caller provides isolation), and Rollback restores the previous state.
// Several transactions may be open at once as long as they touch disjoint
// key ranges. Commit appends one log record holding all of the
// transaction's operations; the record's CRC makes it atomic.
//
// For disk stores the index keeps only keys plus the file offset and length
// of each committed value; values are read with ReadAt on demand. Values of
// not yet committed transactions are held in memory until Commit. Memory
// stores (OpenMemory) keep everything in memory and never touch the disk.
//
// # File format
//
// All integers are little-endian; "uvarint" is encoding/binary's unsigned
// varint.
//
//	file    = header record*
//	header  = "BGIDBKV1"                       (8 bytes: magic + version)
//	record  = length:u32 crc:u32 payload       (crc = CRC-32C/Castagnoli of payload)
//	payload = 0x01 op*                         (0x01 = batch; length >= 1)
//	op      = 0x01 uvarint(klen) key uvarint(vlen) value     put
//	        | 0x02 uvarint(klen) key                         delete
//	        | 0x03 uvarint(lolen) lo uvarint(hilen) hi       delete keys in [lo, hi)
//	        | 0x04 uvarint(lolen) lo                         delete keys >= lo
//
// Keys are at most MaxKeySize bytes. On open the records are replayed in
// order. Replay stops at the first record that is incomplete, has a bad CRC,
// a zero or impossible length (beyond the end of the file), or malformed
// operations (unknown op, oversized key, lengths running past the payload,
// trailing garbage); nothing of that record is applied, everything before it
// is kept, and the file is truncated to the end of the last good record so
// later appends are clean. Stopping at a torn tail (a zero placeholder
// header or the file ending inside a record: an interrupted append) is
// silent; stopping at a complete but damaged record first copies the
// whole file aside (SetAside: path.corrupt-<time>, newest three kept), and
// if that copy fails Open fails rather than cut the data off. A missing
// header makes the store start empty; a wrong one (not a store file, or a
// newer format) moves the file aside and starts empty, never overwriting
// it. Replay never allocates more than the
// bytes actually present in the file and never trusts a length field before
// checking it against the remaining bytes. Records larger than the current
// Options.MaxRecordSize are still accepted on replay (they are streamed, not
// buffered), so lowering the limit never loses data.
//
// # Compaction
//
// After a Commit, when no transaction is open and the log is larger than
// max(Options.CompactMinBytes, 2 * LiveBytes()), the live data is rewritten
// as a snapshot: a temporary file ".<name>.compact-<random>" in the same
// directory receives the header and put-only records of about 4 MiB each
// (values are streamed from the old log), is fsynced and renamed over the
// log, and the directory is fsynced. A failed compaction leaves the old log
// in place and in use; after a failure the next attempt waits until the log
// has grown by another CompactMinBytes. Stray temporary files of an
// interrupted compaction are removed by Open.
//
// # Iteration
//
// Ascend and Descend collect keys in small batches under the store lock and
// call fn outside of it, so fn may call any Store or Txn method (including
// writes). Changes made between batches may or may not be observed by the
// running iteration; keys are always delivered in strictly increasing
// (Ascend) or decreasing (Descend) order and never twice.
package kv
