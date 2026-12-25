//go:build race

package proxyquality

// The race detector makes the 500-slot stress test many times slower; the
// functional path is covered by the other scheduler tests under -race.
const t03RaceEnabled = true
