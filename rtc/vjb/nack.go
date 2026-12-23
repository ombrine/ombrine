package vjb

import "time"

// NACK scheduling (libwebrtc's NackRequester, simplified). A sequence gap
// adds the missing numbers to the list. The first request for a number
// goes out once ordinary reordering is ruled out: after the 90th
// percentile of the time reordered packets have turned up late (at least
// reorderWait, at most maxReorderWait). Repeats go out every RTT, up to
// maxRetries times.

const (
	maxRetries     = 10
	reorderWait    = 5 * time.Millisecond
	maxReorderWait = 50 * time.Millisecond
	reorderSamples = 64
	defaultRTT     = 100 * time.Millisecond
	minResend      = 5 * time.Millisecond
	maxNackPerPoll = 255
)

type nackEntry struct {
	seq      int64
	detected time.Time
	sentAt   time.Time
	retries  int
}

type nackList struct {
	entries []nackEntry // sorted by seq
	reorder [reorderSamples]time.Duration
	rn      int
	rpos    int
	out     []uint16
}

func (n *nackList) init(max int) {
	n.entries = make([]nackEntry, 0, max)
	n.out = make([]uint16, 0, maxNackPerPoll)
}

// add appends the missing range [from, to]; ok is false when it would
// exceed the capacity (the caller clears and asks for a key frame).
func (n *nackList) add(now time.Time, from, to int64) bool {
	if to < from {
		return true
	}
	if int64(cap(n.entries)-len(n.entries)) < to-from+1 {
		return false
	}
	for s := from; s <= to; s++ {
		n.entries = append(n.entries, nackEntry{seq: s, detected: now})
	}
	return true
}

// remove drops seq (it arrived); it reports whether it was listed,
// whether a request had been sent, and when the gap was detected.
func (n *nackList) remove(seq int64) (listed, sent bool, detected time.Time) {
	lo, hi := 0, len(n.entries)
	for lo < hi {
		m := (lo + hi) / 2
		if n.entries[m].seq < seq {
			lo = m + 1
		} else {
			hi = m
		}
	}
	if lo < len(n.entries) && n.entries[lo].seq == seq {
		sent = !n.entries[lo].sentAt.IsZero()
		detected = n.entries[lo].detected
		copy(n.entries[lo:], n.entries[lo+1:])
		n.entries = n.entries[:len(n.entries)-1]
		return true, sent, detected
	}
	return false, false, time.Time{}
}

// dropBefore removes entries older than seq (no longer useful).
func (n *nackList) dropBefore(seq int64) {
	i := 0
	for i < len(n.entries) && n.entries[i].seq < seq {
		i++
	}
	if i > 0 {
		copy(n.entries, n.entries[i:])
		n.entries = n.entries[:len(n.entries)-i]
	}
}

func (n *nackList) clear() { n.entries = n.entries[:0] }

// addReorder records how late (since its gap was seen) a reordered packet
// arrived.
func (n *nackList) addReorder(d time.Duration) {
	n.reorder[n.rpos] = min(max(d, 0), time.Second)
	n.rpos = (n.rpos + 1) % reorderSamples
	n.rn = min(n.rn+1, reorderSamples)
}

// wait returns how long to wait before the first request.
func (n *nackList) wait() time.Duration {
	if n.rn == 0 {
		return reorderWait
	}
	var tmp [reorderSamples]time.Duration
	copy(tmp[:], n.reorder[:n.rn])
	s := tmp[:n.rn]
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
	return min(max(s[min(len(s)-1, len(s)*9/10)]+time.Millisecond, reorderWait), maxReorderWait)
}

// poll returns the sequence numbers to request now, the number of entries
// that ran out of retries, and the next time something becomes due.
func (n *nackList) poll(now time.Time, rtt time.Duration) (seqs []uint16, expired int, next time.Time) {
	n.out = n.out[:0]
	resend := max(rtt, minResend)
	wait := n.wait()
	keep := n.entries[:0]
	for _, e := range n.entries {
		var due time.Time
		if e.sentAt.IsZero() {
			due = e.detected.Add(wait)
		} else {
			due = e.sentAt.Add(resend)
		}
		if !due.After(now) && len(n.out) < maxNackPerPoll {
			if e.retries >= maxRetries {
				expired++
				continue
			}
			e.retries++
			e.sentAt = now
			n.out = append(n.out, uint16(e.seq))
			due = now.Add(resend)
		}
		if next.IsZero() || due.Before(next) {
			next = due
		}
		keep = append(keep, e)
	}
	n.entries = keep
	return n.out, expired, next
}
