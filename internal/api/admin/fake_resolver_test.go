package admin_test

import (
	"context"
	"errors"
)

// noLookupResolver fails every host lookup, so URL validation in tests never
// reaches real DNS. A failed lookup is tolerated by the validator.
type noLookupResolver struct{}

// LookupHost always returns an error.
func (noLookupResolver) LookupHost(context.Context, string) ([]string, error) {
	return nil, errors.New("lookup disabled in tests")
}
