package update

import (
	"net/http"
	"testing"
	"time"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestCheckRecovers(t *testing.T) {
	prev := initialDelay
	initialDelay = time.Millisecond
	t.Cleanup(func() { initialDelay = prev })
	logs := &recoverytest.Logs{}
	c := NewChecker("0.0.1", newMapSettings(), logs.Logger())
	c.client = &http.Client{Transport: recoverytest.Transport{}}

	stop := c.Start()
	defer stop()

	logs.Wait(t, "update.check", 1)
}
