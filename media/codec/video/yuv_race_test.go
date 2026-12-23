//go:build race

package video

// yuvRace: sync.Pool drops items at random under the race detector, so
// allocation counts are meaningless there.
const yuvRace = true
