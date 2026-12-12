package health

import "net/http"

// SetHTTPClientForTest replaces the probe HTTP client so tests can route AWS
// host names to local servers.
func (c *Checker) SetHTTPClientForTest(client *http.Client) {
	c.client = client
}

// RunFunctionalPassForTest runs one synchronous functional probe pass over
// every registry target.
func (c *Checker) RunFunctionalPassForTest() {
	c.runAll(levelFunctional)
}

// RunHealthPassForTest runs one synchronous health probe pass over every
// registry target.
func (c *Checker) RunHealthPassForTest() {
	c.runAll(levelHealth)
}
