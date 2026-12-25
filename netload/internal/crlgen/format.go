package main

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"sort"
	"time"
)

// Binary format of revlist.gz (decompressed):
//
//   Header (56 bytes, little-endian):
//     [0:8]   Magic = "OMBRREV1"
//     [8:18]  BuildDate = ASCII "YYYY-MM-DD"
//     [18:20] LeafMaxAgeDays (uint16; 0 = all key-compromise leaves)
//     [20:24] BucketCount (uint32)
//     [24:28] TotalEntries (uint32)
//     [28:32] IntermediateEntries (uint32)
//     [32:36] LeafEntries (uint32)
//     [36:40] SourceCAs (uint32)
//     [40:44] SourceCRLs (uint32)
//     [44:48] FailedCRLs (uint32)
//     [48:56] Reserved (8 zero bytes)
//
//   Bucket directory (BucketCount * 44 bytes, strictly ascending by
//   (SPKIHash, SerialLen)):
//     [0:32]  SPKIHash = SHA-256(issuer.RawSubjectPublicKeyInfo)
//     [32]    SerialLen (1..32)
//     [33:36] Zero padding
//     [36:40] Offset (uint32, byte offset in decompressed payload)
//     [40:44] Count (uint32, >= 1)
//
//   Serial pool: for each bucket in order, Count packed big-endian
//   canonical serials of exact length SerialLen, strictly ascending.

const (
	revMagic      = "OMBRREV1"
	revHeaderSize = 56
	revBucketSize = 44
)

type listMeta struct {
	BuildDate           string // YYYY-MM-DD
	LeafMaxAgeDays      uint16
	IntermediateEntries uint32
	LeafEntries         uint32
	SourceCAs           uint32
	SourceCRLs          uint32
	FailedCRLs          uint32
}

type revKey struct {
	spki   [32]byte
	serial string // canonical bytes, 1..32 bytes
}

type bucketKey struct {
	spki [32]byte
	slen byte
}

// encodeRevList builds the uncompressed binary table and compresses it
// deterministically with gzip.
func encodeRevList(meta listMeta, keys []revKey, gzComment string) (raw, gz []byte, err error) {
	if len(meta.BuildDate) != 10 {
		return nil, nil, fmt.Errorf("invalid build date %q", meta.BuildDate)
	}

	// Group by (spki, len(serial)), deduplicating identical keys.
	grouped := make(map[bucketKey][]string)
	for _, k := range keys {
		if len(k.serial) == 0 || len(k.serial) > maxRevSerialLen {
			continue
		}
		bk := bucketKey{spki: k.spki, slen: byte(len(k.serial))}
		grouped[bk] = append(grouped[bk], k.serial)
	}

	bkeys := make([]bucketKey, 0, len(grouped))
	for bk := range grouped {
		bkeys = append(bkeys, bk)
	}
	sort.Slice(bkeys, func(i, j int) bool {
		if c := bytes.Compare(bkeys[i].spki[:], bkeys[j].spki[:]); c != 0 {
			return c < 0
		}
		return bkeys[i].slen < bkeys[j].slen
	})

	type bucket struct {
		key     bucketKey
		serials []string
		offset  uint32
	}
	buckets := make([]bucket, 0, len(bkeys))
	totalEntries := uint64(0)
	serialBytes := uint64(0)
	for _, bk := range bkeys {
		sers := grouped[bk]
		sort.Strings(sers)
		// Deduplicate in place.
		out := sers[:0]
		for _, s := range sers {
			if len(out) == 0 || out[len(out)-1] != s {
				out = append(out, s)
			}
		}
		if len(out) == 0 {
			continue
		}
		buckets = append(buckets, bucket{key: bk, serials: out})
		totalEntries += uint64(len(out))
		serialBytes += uint64(len(out)) * uint64(bk.slen)
	}

	if uint64(meta.IntermediateEntries)+uint64(meta.LeafEntries) != totalEntries {
		return nil, nil, fmt.Errorf("revocation list metadata mismatch: %d intermediates + %d leaves != %d total",
			meta.IntermediateEntries, meta.LeafEntries, totalEntries)
	}

	dirSize := uint64(len(buckets)) * revBucketSize
	totalSize := uint64(revHeaderSize) + dirSize + serialBytes
	if totalSize > 1<<31 {
		return nil, nil, fmt.Errorf("revocation list too large (%d bytes)", totalSize)
	}

	buf := make([]byte, totalSize)
	copy(buf[0:8], revMagic)
	copy(buf[8:18], meta.BuildDate)
	binary.LittleEndian.PutUint16(buf[18:20], meta.LeafMaxAgeDays)
	binary.LittleEndian.PutUint32(buf[20:24], uint32(len(buckets)))
	binary.LittleEndian.PutUint32(buf[24:28], uint32(totalEntries))
	binary.LittleEndian.PutUint32(buf[28:32], meta.IntermediateEntries)
	binary.LittleEndian.PutUint32(buf[32:36], meta.LeafEntries)
	binary.LittleEndian.PutUint32(buf[36:40], meta.SourceCAs)
	binary.LittleEndian.PutUint32(buf[40:44], meta.SourceCRLs)
	binary.LittleEndian.PutUint32(buf[44:48], meta.FailedCRLs)

	curSerialOff := uint32(revHeaderSize + dirSize)
	for i := range buckets {
		b := &buckets[i]
		b.offset = curSerialOff
		dirOff := revHeaderSize + i*revBucketSize
		copy(buf[dirOff:dirOff+32], b.key.spki[:])
		buf[dirOff+32] = b.key.slen
		binary.LittleEndian.PutUint32(buf[dirOff+36:dirOff+40], b.offset)
		binary.LittleEndian.PutUint32(buf[dirOff+40:dirOff+44], uint32(len(b.serials)))

		for _, s := range b.serials {
			copy(buf[curSerialOff:curSerialOff+uint32(b.key.slen)], s)
			curSerialOff += uint32(b.key.slen)
		}
	}

	var gbuf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&gbuf, gzip.BestCompression)
	if err != nil {
		return nil, nil, err
	}
	zw.Header = gzip.Header{Comment: gzComment, ModTime: time.Time{}, OS: 255}
	if _, err := zw.Write(buf); err != nil {
		return nil, nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	return buf, gbuf.Bytes(), nil
}
