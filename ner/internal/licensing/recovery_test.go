// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package licensing

import (
	"strings"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestLicenseCheckRecovers(t *testing.T) {
	srv := newServer(t, active())
	f := start(t, srv, newMemory(), "", func(c *Config) {
		c.CheckInterval = time.Millisecond
		c.Reload = func() (string, error) { panic(recoverytest.Marker) }
	})

	// The second failure shows that the checks go on after the first.
	f.logs.await(t, "background task failed")
	f.logs.await(t, "background task failed")
	got := f.logs.String()
	if !strings.Contains(got, `"place":"ner.license_check"`) || strings.Contains(got, recoverytest.Marker) {
		t.Errorf("logs = %s", got)
	}
}
