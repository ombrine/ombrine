//go:build !race

package sctp

// raceSlowdown scales wall-clock bounds in tests (see racebuild_on_test.go).
const raceSlowdown = 1
