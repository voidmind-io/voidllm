//go:build !race

package pii

// raceEnabled scales the time bounds of the adversarial input tests: the race
// detector slows detection by an order of magnitude.
const raceEnabled = false
