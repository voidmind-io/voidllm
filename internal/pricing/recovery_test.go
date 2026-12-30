package pricing

import (
	"context"
	"net/http"
	"testing"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
)

func TestRefreshRecovers(t *testing.T) {
	logs := &recoverytest.Logs{}
	m, err := NewManager(Options{
		Enabled: true,
		Client:  NewClient("http://127.0.0.1:1", "test", &http.Client{Transport: recoverytest.Transport{}}),
		Log:     logs.Logger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	before := m.Catalog()

	m.RefreshOnce(context.Background())
	m.RefreshOnce(context.Background())

	logs.Wait(t, "pricing.refresh", 2)
	if m.Catalog() != before || m.Status().LastErrorCode == "" {
		t.Errorf("status = %+v, want a failed refresh with the catalog kept", m.Status())
	}
}
