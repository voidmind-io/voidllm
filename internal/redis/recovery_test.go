// SPDX-License-Identifier: LicenseRef-VoidLLM-Enterprise

package redis_test

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"

	"github.com/voidmind-io/voidllm/internal/recovery/recoverytest"
	voidredis "github.com/voidmind-io/voidllm/internal/redis"
)

func TestSubscribeInvalidationsRecovers(t *testing.T) {
	mr := miniredis.RunT(t)
	client, err := voidredis.New("redis://"+mr.Addr(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	logs := &recoverytest.Logs{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go client.SubscribeInvalidations(ctx, logs.Logger(), func(string, string) { panic(recoverytest.Marker) })

	deadline := time.Now().Add(5 * time.Second)
	for len(mr.PubSubChannels("*")) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("not subscribed")
		}
		time.Sleep(time.Millisecond)
	}
	for range 2 {
		if err := client.PublishInvalidation(ctx, voidredis.ChannelKeys, "reload"); err != nil {
			t.Fatal(err)
		}
	}
	logs.Wait(t, "redis.invalidation", 2)
}
