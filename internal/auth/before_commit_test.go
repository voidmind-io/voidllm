package auth

import (
	"context"
	"errors"
	"testing"

	"github.com/voidmind-io/voidllm/internal/cache"
	"github.com/voidmind-io/voidllm/internal/db"
	"github.com/voidmind-io/voidllm/pkg/keygen"
)

func teamKeyRecords() func(context.Context) ([]db.KeyRecord, []error, error) {
	return func(context.Context) ([]db.KeyRecord, []error, error) {
		return []db.KeyRecord{{ID: "k1", KeyHash: "h1", KeyType: keygen.KeyTypeTeam, OrgID: "o", TeamActive: true}}, nil, nil
	}
}

func TestLoadKeysIntoCache_BeforeCommitRunsBeforeInstall(t *testing.T) {
	t.Parallel()
	kc := cache.New[string, KeyInfo]()
	var visibleInHook bool
	err := loadKeysIntoCacheWith(context.Background(), teamKeyRecords(), kc, discardLogger(), func(context.Context) error {
		_, visibleInHook = kc.Get("h1")
		return nil
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if visibleInHook {
		t.Errorf("key was in the cache while the allowlists were being loaded")
	}
	if _, ok := kc.Get("h1"); !ok {
		t.Errorf("key missing after load")
	}
}

func TestLoadKeysIntoCache_FailedBeforeCommitKeepsCacheUnchanged(t *testing.T) {
	t.Parallel()
	kc := cache.New[string, KeyInfo]()
	errBoom := errors.New("boom")
	err := loadKeysIntoCacheWith(context.Background(), teamKeyRecords(), kc, discardLogger(), func(context.Context) error { return errBoom })
	if !errors.Is(err, errBoom) {
		t.Fatalf("error = %v, want boom", err)
	}
	if _, ok := kc.Get("h1"); ok {
		t.Errorf("key installed although its allowlists could not be loaded")
	}
}

func TestReloader_SetBeforeCommitAppliesToEveryReload(t *testing.T) {
	t.Parallel()
	kc := cache.New[string, KeyInfo]()
	r := newDBReloader(teamKeyRecords(), kc, discardLogger())
	t.Cleanup(r.Stop)
	var calls int
	r.SetBeforeCommit(func(context.Context) error { calls++; return nil })
	for i := 0; i < 2; i++ {
		if err := r.Reload(context.Background()); err != nil {
			t.Fatalf("reload: %v", err)
		}
	}
	if calls != 2 {
		t.Errorf("hook ran %d times, want 2", calls)
	}
	r.SetBeforeCommit(func(context.Context) error { return errors.New("no access") })
	kc.Delete("h1")
	if err := r.Reload(context.Background()); err == nil {
		t.Errorf("reload succeeded despite failing hook")
	}
	if _, ok := kc.Get("h1"); ok {
		t.Errorf("key installed by a reload whose hook failed")
	}
}
