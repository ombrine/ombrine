package netload

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/binary"
	"errors"
	"io"
	"math/big"
	"sync"
	"sync/atomic"
)

// Built-in certificate revocation list: revoked intermediate CA
// certificates (any reason) and leaf certificates revoked for
// keyCompromise, built at release time from the CRLs publicly trusted
// TLS CAs disclose in CCADB (netload/internal/crlgen). The browser
// never fetches CRLs or OCSP responses at run time.
//
// Format of revlist.gz (decompressed, little-endian):
//   - 56-byte header: magic "OMBRREV1", ASCII build date "YYYY-MM-DD",
//     leafMaxAgeDays (uint16), bucketCount, totalEntries,
//     intermediateEntries, leafEntries, sourceCAs, sourceCRLs,
//     failedCRLs (uint32 each), 8 reserved zero bytes.
//   - bucketCount * 44-byte directory, sorted strictly ascending by
//     (issuerSPKISHA256[32], serialLen[1]): SPKI hash, serialLen (1..32),
//     3 zero pad bytes, serialPoolOffset (uint32), count (uint32).
//   - Contiguous serial pool: packed big-endian canonical serials
//     (minimal unsigned bytes; single 0x00 for zero), strictly ascending
//     within each bucket.
//
// The inflated bytes stay in a single flat []byte (no pointers for the
// garbage collector to scan) and lookups binary-search in place with
// zero heap allocations.
//
// To refresh the list, run `go generate ./netload`.
//
//go:generate go run ./internal/crlgen -out revlist.gz

//go:embed revlist.gz
var revListGz []byte

const (
	revListMagic      = "OMBRREV1"
	revListHeaderSize = 56
	revListBucketSize = 44
	maxRevListBytes   = 32 << 20
	maxRevSerialLen   = 32
	// verifyChains checks every certificate of up to maxRevChains
	// chains of up to maxRevChainLen certificates. Real chains are 2 to
	// 5 certificates; anything beyond these bounds fails closed.
	maxRevChains   = 64
	maxRevChainLen = 32
)

// errRevChainUnchecked fails a connection whose verified chains exceed
// the revocation check's bounds, so none could be checked completely.
var errRevChainUnchecked = errors.New("netload: certificate chain too long to check against the revocation list")

// RevocationListError fails a connection when any certificate in a
// verified chain appears on the built-in revocation list.
type RevocationListError struct {
	Subject string // the revoked certificate's subject
	IsCA    bool   // true when the matched certificate is an intermediate CA
}

func (e *RevocationListError) Error() string {
	return "The site's certificate (or its issuer) has been revoked"
}

// RevocationListMeta describes the embedded certificate revocation list
// (shown on about:version).
type RevocationListMeta struct {
	BuildDate           string // UTC YYYY-MM-DD, empty if unavailable
	LeafMaxAgeDays      uint16 // 0 means all key-compromise leaves kept
	TotalEntries        uint32
	IntermediateEntries uint32
	LeafEntries         uint32
	SourceCAs           uint32
	SourceCRLs          uint32
	FailedCRLs          uint32
}

type revTable struct {
	data    []byte // decompressed OMBRREV1 payload
	buckets int
	meta    RevocationListMeta
}

var revList = sync.OnceValue(func() *revTable {
	t, err := inflateRevList(revListGz)
	if err != nil {
		return &revTable{}
	}
	return t
})

// revListOverride lets tests install a synthetic revocation table
// without modifying the embedded data.
var revListOverride atomic.Pointer[revTable]

func activeRevTable() *revTable {
	if t := revListOverride.Load(); t != nil {
		return t
	}
	return revList()
}

// RevocationListInfo returns metadata for the built-in revocation list.
func RevocationListInfo() RevocationListMeta {
	return activeRevTable().meta
}

var errRevListInvalid = errors.New("netload: invalid revocation list")

// inflateRevList decompresses and strictly validates a revlist.gz image.
func inflateRevList(gz []byte) (*revTable, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	defer zr.Close()
	data, err := io.ReadAll(io.LimitReader(zr, maxRevListBytes+1))
	if err != nil {
		return nil, err
	}
	if err := zr.Close(); err != nil {
		return nil, err
	}
	if len(data) > maxRevListBytes {
		return nil, errRevListInvalid
	}
	return parseRevList(data)
}

func parseRevList(data []byte) (*revTable, error) {
	if len(data) < revListHeaderSize || len(data) > maxRevListBytes || string(data[0:8]) != revListMagic {
		return nil, errRevListInvalid
	}
	dateBytes := data[8:18]
	if !validBuildDate(dateBytes) {
		return nil, errRevListInvalid
	}
	for _, b := range data[48:56] {
		if b != 0 {
			return nil, errRevListInvalid
		}
	}

	buckets := binary.LittleEndian.Uint32(data[20:24])
	totalEntries := binary.LittleEndian.Uint32(data[24:28])
	meta := RevocationListMeta{
		BuildDate:           string(dateBytes),
		LeafMaxAgeDays:      binary.LittleEndian.Uint16(data[18:20]),
		TotalEntries:        totalEntries,
		IntermediateEntries: binary.LittleEndian.Uint32(data[28:32]),
		LeafEntries:         binary.LittleEndian.Uint32(data[32:36]),
		SourceCAs:           binary.LittleEndian.Uint32(data[36:40]),
		SourceCRLs:          binary.LittleEndian.Uint32(data[40:44]),
		FailedCRLs:          binary.LittleEndian.Uint32(data[44:48]),
	}

	dirEnd := int64(revListHeaderSize) + int64(buckets)*revListBucketSize
	if dirEnd > int64(len(data)) {
		return nil, errRevListInvalid
	}

	expectedOff := dirEnd
	var counted uint64
	var prevKey [33]byte
	for i := uint32(0); i < buckets; i++ {
		off := revListHeaderSize + int(i)*revListBucketSize
		slen := int(data[off+32])
		if slen < 1 || slen > maxRevSerialLen {
			return nil, errRevListInvalid
		}
		if data[off+33] != 0 || data[off+34] != 0 || data[off+35] != 0 {
			return nil, errRevListInvalid
		}
		boff := int64(binary.LittleEndian.Uint32(data[off+36 : off+40]))
		cnt := int64(binary.LittleEndian.Uint32(data[off+40 : off+44]))
		if cnt < 1 || boff != expectedOff {
			return nil, errRevListInvalid
		}
		if i > 0 && bytes.Compare(data[off:off+33], prevKey[:]) <= 0 {
			return nil, errRevListInvalid
		}
		copy(prevKey[:], data[off:off+33])

		span := cnt * int64(slen)
		if span < 0 || boff+span > int64(len(data)) {
			return nil, errRevListInvalid
		}
		// Verify strictly ascending serials inside the bucket.
		base := int(boff)
		for j := int64(1); j < cnt; j++ {
			p0 := base + int(j-1)*slen
			p1 := base + int(j)*slen
			if bytes.Compare(data[p0:p0+slen], data[p1:p1+slen]) >= 0 {
				return nil, errRevListInvalid
			}
		}
		expectedOff = boff + span
		counted += uint64(cnt)
	}
	if expectedOff != int64(len(data)) || counted != uint64(totalEntries) ||
		uint64(meta.IntermediateEntries)+uint64(meta.LeafEntries) != counted {
		return nil, errRevListInvalid
	}

	return &revTable{
		data:    data,
		buckets: int(buckets),
		meta:    meta,
	}, nil
}

func validBuildDate(b []byte) bool {
	if len(b) != 10 || b[4] != '-' || b[7] != '-' {
		return false
	}
	for i, c := range b {
		if i == 4 || i == 7 {
			continue
		}
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// contains reports whether (spki, serial) is in the table. It performs
// zero heap allocations.
func (t *revTable) contains(spki [32]byte, serial []byte) bool {
	slen := len(serial)
	if t == nil || t.buckets == 0 || slen < 1 || slen > maxRevSerialLen {
		return false
	}
	d := t.data

	// Binary search bucket directory for (spki, byte(slen)).
	lo, hi := 0, t.buckets
	found := -1
	for lo < hi {
		mid := lo + (hi-lo)/2
		off := revListHeaderSize + mid*revListBucketSize
		c := bytes.Compare(d[off:off+32], spki[:])
		if c == 0 {
			b := d[off+32]
			if b < byte(slen) {
				c = -1
			} else if b > byte(slen) {
				c = 1
			}
		}
		if c == 0 {
			found = off
			break
		}
		if c < 0 {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if found < 0 {
		return false
	}

	// Binary search packed fixed-width serials in the bucket.
	base := int(binary.LittleEndian.Uint32(d[found+36 : found+40]))
	cnt := int(binary.LittleEndian.Uint32(d[found+40 : found+44]))
	slo, shi := 0, cnt
	for slo < shi {
		mid := slo + (shi-slo)/2
		p := base + mid*slen
		c := bytes.Compare(d[p:p+slen], serial)
		if c == 0 {
			return true
		}
		if c < 0 {
			slo = mid + 1
		} else {
			shi = mid
		}
	}
	return false
}

// canonicalSerial writes the canonical minimal big-endian unsigned bytes
// of s into buf (which must be at least maxRevSerialLen bytes) without
// allocating. Returns nil if s is nil, negative, or exceeds len(buf).
func canonicalSerial(s *big.Int, buf []byte) []byte {
	if s == nil || s.Sign() < 0 || len(buf) == 0 {
		return nil
	}
	if s.Sign() == 0 {
		buf[0] = 0
		return buf[:1]
	}
	n := (s.BitLen() + 7) / 8
	if n > len(buf) {
		return nil
	}
	s.FillBytes(buf[:n])
	return buf[:n]
}

// verifyChains checks verified certificate chains against t. Following
// RFC 5280 and Chromium path validation, the connection is allowed if at
// least one verified chain has no revoked certificate (so a retired
// cross-signed intermediate on an alternate chain does not break a valid
// path), and rejected if every verified chain contains a revoked
// certificate. Only a chain checked completely can allow the connection:
// chains longer than maxRevChainLen and chains beyond the first
// maxRevChains are never trusted, so a revoked certificate cannot hide
// past the bounds. Allocation-free when no certificate matches.
func (t *revTable) verifyChains(chains [][]*x509.Certificate) error {
	if t == nil || t.buckets == 0 || len(chains) == 0 {
		return nil
	}
	var sbuf [maxRevSerialLen]byte
	var firstErr error
	for ci := 0; ci < len(chains) && ci < maxRevChains; ci++ {
		ch := chains[ci]
		if len(ch) == 0 {
			continue
		}
		if len(ch) > maxRevChainLen {
			continue // can't be checked completely: never allows the connection
		}
		var chainErr error
		for i := 0; i+1 < len(ch); i++ {
			cert := ch[i]
			issuer := ch[i+1]
			if cert == nil || issuer == nil {
				continue
			}
			serial := canonicalSerial(cert.SerialNumber, sbuf[:])
			if len(serial) == 0 {
				continue
			}
			spki := sha256.Sum256(issuer.RawSubjectPublicKeyInfo)
			if t.contains(spki, serial) {
				chainErr = &RevocationListError{Subject: certName(cert), IsCA: i > 0}
				break
			}
		}
		if chainErr == nil {
			return nil
		}
		if firstErr == nil {
			firstErr = chainErr
		}
	}
	if firstErr == nil {
		firstErr = errRevChainUnchecked
	}
	return firstErr
}

// VerifyRevocationList is a tls.Config VerifyConnection check: it rejects
// any connection whose verified chains contain a certificate listed on
// the built-in revocation list. It does nothing for a connection without
// verified chains.
func VerifyRevocationList(cs tls.ConnectionState) error {
	if len(cs.VerifiedChains) == 0 {
		return nil
	}
	return activeRevTable().verifyChains(cs.VerifiedChains)
}
