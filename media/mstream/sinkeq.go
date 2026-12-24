package mstream

import "reflect"

// comparableSink reports whether s can be told apart from other sinks.
// == on interface values panics when both hold the same uncomparable
// dynamic type (a func type, a struct with a func field); a panic in
// Remove*Sink, under the track's lock, used to leave the lock held so the
// next Stop deadlocked. Sinks must be comparable (pointers usually are):
// an uncomparable one could never be removed, so Add*Sink ignores it.
func comparableSink(s any) bool {
	t := reflect.TypeOf(s)
	return t != nil && t.Comparable()
}

// sameSink is a == b for sinks, false (no panic) for uncomparable ones.
func sameSink(a, b any) bool {
	ta := reflect.TypeOf(a)
	if ta != reflect.TypeOf(b) || ta == nil || !ta.Comparable() {
		return false
	}
	return a == b
}
