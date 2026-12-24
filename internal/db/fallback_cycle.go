package db

import "errors"

// fallbackCycleMaxSteps bounds the walk of FallbackCycle. It is larger than any
// allowed fallback depth, to catch chains that should not be stored.
const fallbackCycleMaxSteps = 20

// ErrFallbackCycle is returned by FallbackCycle when a fallback would close a
// cycle.
var ErrFallbackCycle = errors.New("fallback cycle")

// FallbackCycle reports whether a fallback from sourceID to targetID would
// close a cycle, which includes a self-reference: it returns ErrFallbackCycle
// then. next returns the stored fallback ID of a model, or "" where the chain
// ends. An error of next is returned as it is.
func FallbackCycle(sourceID, targetID string, next func(id string) (string, error)) error {
	current := targetID
	for range fallbackCycleMaxSteps + 1 {
		switch current {
		case "":
			return nil
		case sourceID:
			return ErrFallbackCycle
		}
		var err error
		if current, err = next(current); err != nil {
			return err
		}
	}
	return nil
}
