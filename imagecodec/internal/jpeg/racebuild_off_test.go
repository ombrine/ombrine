//go:build !race

package jpeg

// raceSlowdown scales wall-clock bounds in tests (see racebuild_on_test.go).
const raceSlowdown = 1
