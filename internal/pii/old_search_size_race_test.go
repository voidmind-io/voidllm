//go:build race

package pii

// comparedBodies is smaller under the race detector, which slows the detectors
// down about tenfold.
const comparedBodies = 500
