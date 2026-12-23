package webapi

// withoutAt returns s without its element i, in a fresh backing array
// (nil when nothing is left). For copy-on-write slices whose old header
// may still be held by readers: append(s[:i:i], s[i+1:]...) reuses the
// array when i is the last index, and that array keeps the removed
// element (a listener, an observer, a worker) reachable for as long as
// the slice lives. Slices without such readers use slices.Delete, which
// zeroes the vacated tail.
func withoutAt[T any](s []T, i int) []T {
	if len(s) <= 1 {
		return nil
	}
	out := make([]T, 0, len(s)-1)
	out = append(out, s[:i]...)
	return append(out, s[i+1:]...)
}
