//go:build race

package pdfrender

// raceBuild: the race detector slows painting about tenfold (timing
// assertions scale with it).
const raceBuild = true
