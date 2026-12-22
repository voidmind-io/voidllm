package mcp_test

import (
	"context"
	"sync"
)

// manualContext is a context whose end the test decides, so that no deadline
// can expire before the code under test has even been entered.
type manualContext struct {
	context.Context

	done     chan struct{}
	observed chan struct{}
	once     sync.Once

	mu  sync.Mutex
	err error
}

func newManualContext() *manualContext {
	return &manualContext{
		Context:  context.Background(),
		done:     make(chan struct{}),
		observed: make(chan struct{}),
	}
}

// Done implements context.Context and records that someone started waiting.
func (c *manualContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.observed) })
	return c.done
}

// Err implements context.Context.
func (c *manualContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// end ends the context with err. It must be called at most once.
func (c *manualContext) end(err error) {
	c.mu.Lock()
	c.err = err
	c.mu.Unlock()
	close(c.done)
}
