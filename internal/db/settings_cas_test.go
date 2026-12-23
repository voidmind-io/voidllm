package db

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
)

func TestCompareAndSwapSetting(t *testing.T) {
	t.Parallel()
	forEachDialect(t, func(t *testing.T, d *DB) {
		ctx := context.Background()
		step := func(old, value string, want bool, stored string) {
			t.Helper()
			got, err := d.CompareAndSwapSetting(ctx, "k", old, value)
			if err != nil {
				t.Fatalf("CompareAndSwapSetting(%q, %q): %v", old, value, err)
			}
			now, err := d.GetSetting(ctx, "k")
			if err != nil {
				t.Fatalf("GetSetting: %v", err)
			}
			if got != want || now != stored {
				t.Errorf("CompareAndSwapSetting(%q, %q) = %t with %q stored, want %t with %q", old, value, got, now, want, stored)
			}
		}
		step("x", "a", false, "")  // not set, another value expected
		step("", "a", true, "a")   // not set
		step("", "b", false, "a")  // set, nothing expected
		step("x", "b", false, "a") // changed meanwhile
		step("a", "b", true, "b")
		step("b", "", true, "")
		step("", "c", true, "c") // empty counts as not set

		var wins atomic.Int64
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				swapped, err := d.CompareAndSwapSetting(ctx, "k", "c", "d")
				if err != nil {
					t.Error(err)
				}
				if swapped {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Errorf("concurrent writers that won = %d, want 1", wins.Load())
		}
	})
}
