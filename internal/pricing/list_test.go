package pricing

import (
	"reflect"
	"testing"
)

func TestEntryKind(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		e    Entry
		want string
	}{
		{"explicit type", Entry{Type: "image", Output: fp(1)}, "image"},
		{"chat by output", Entry{Output: fp(1)}, KindChat},
		{"embedding by missing output", Entry{Input: 1}, KindEmbedding},
	}
	for _, tt := range tests {
		if got := tt.e.Kind(); got != tt.want {
			t.Errorf("%s: Kind = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func listingIDs(ls []Listing) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.ModelID
	}
	return out
}

func TestListingsAndServedIDs(t *testing.T) {
	t.Parallel()
	filler := map[string]Entry{"x": {Input: 1, Output: fp(1)}}
	cat, err := New(fixtureTime, nil, map[string]map[string]Entry{
		ProviderAnthropic: {
			"claude-a": {Input: 1, Output: fp(1), ReleaseDate: "2026-01-01"},
			"claude-b": {Input: 1, Output: fp(1), ReleaseDate: "2026-05-01"},
			"claude-c": {Input: 1, Output: fp(1)},
			"claude-d": {Input: 1, Output: fp(1)},
			"claude-e": {Input: 1, Type: "embedding"},
		},
		ProviderGemini:   {"gemini-1": {Input: 1, Output: fp(1), ReleaseDate: "2026-03-01"}},
		ProviderVertex:   {"gemini-2@default": {Input: 1, Output: fp(1), ReleaseDate: "2026-04-01"}},
		ProviderOpenAI:   filler,
		ProviderBedrock:  filler,
		ProviderAzure:    filler,
		ProviderMistral:  filler,
		ProviderDeepSeek: filler,
		ProviderXAI:      filler,
		ProviderGroq:     filler,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := listingIDs(cat.Listings(ProviderAnthropic)); !reflect.DeepEqual(got, []string{"claude-b", "claude-a", "claude-c", "claude-d", "claude-e"}) {
		t.Errorf("Listings = %v", got)
	}
	if got := listingIDs(cat.ServedIDs(ProviderAnthropic, "claude-", KindChat)); !reflect.DeepEqual(got, []string{"claude-b", "claude-a", "claude-c", "claude-d"}) {
		t.Errorf("ServedIDs chat = %v", got)
	}
	if got := listingIDs(cat.ServedIDs(ProviderAnthropic, "claude-", KindEmbedding)); !reflect.DeepEqual(got, []string{"claude-e"}) {
		t.Errorf("ServedIDs embedding = %v", got)
	}
	if got := listingIDs(cat.ServedIDs(ProviderVertex, "gemini-", KindChat)); !reflect.DeepEqual(got, []string{"gemini-2@default", "gemini-1"}) {
		t.Errorf("ServedIDs vertex = %v", got)
	}
	if got := cat.ServedIDs("vllm", "", KindChat); len(got) != 0 {
		t.Errorf("self-hosted provider has ids: %v", got)
	}
	if !ValidProvider(ProviderGroq) || ValidProvider("vllm") {
		t.Error("ValidProvider mismatch")
	}
}

func TestReduceShard_KeepsTypeAndReleaseDate(t *testing.T) {
	t.Parallel()
	shard := []byte(`{"models":{
		"a":{"type":"chat","release_date":"2026-05-01","cost":{"text":{"input":{"price":1},"output":{"price":2}}}},
		"b":{"type":"embedding","release_date":"2026-05","cost":{"text":{"input":{"price":1}}}},
		"c":{"type":"Bad Type!","cost":{"text":{"input":{"price":1},"output":{"price":2}}}}
	}}`)
	got, err := ReduceShard(shard)
	if err != nil {
		t.Fatal(err)
	}
	if e := got["a"]; e.Type != "" || e.ReleaseDate != "2026-05-01" || e.Kind() != KindChat {
		t.Errorf("a = %+v", e)
	}
	if e := got["b"]; e.Type != "embedding" || e.ReleaseDate != "" {
		t.Errorf("b = %+v", e)
	}
	if e := got["c"]; e.Type != "" {
		t.Errorf("c = %+v, want the invalid type dropped", e)
	}
}
