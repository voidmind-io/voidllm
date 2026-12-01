package dropparams

import (
	"slices"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	t.Parallel()

	got, err := Normalize([]string{" Top_P ", "temperature", "TEMPERATURE", "top_k"})
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	want := []string{"temperature", "top_k", "top_p"}
	if !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestNormalize_Empty(t *testing.T) {
	t.Parallel()

	got, err := Normalize(nil)
	if err != nil {
		t.Fatalf("Normalize: %v", err)
	}
	if got == nil || len(got) != 0 {
		t.Errorf("got %#v, want empty non-nil slice", got)
	}
}

func TestNormalize_Unknown(t *testing.T) {
	t.Parallel()

	_, err := Normalize([]string{"temperature", "messages"})
	if err == nil {
		t.Fatal("expected error for unknown value")
	}
	if !strings.Contains(err.Error(), `"messages"`) {
		t.Errorf("error %q does not name the value", err)
	}
}

func TestJoinSplit(t *testing.T) {
	t.Parallel()

	if got := Split(""); got != nil {
		t.Errorf("Split(\"\") = %v, want nil", got)
	}
	in := []string{"seed", "stop"}
	if got := Split(Join(in)); !slices.Equal(got, in) {
		t.Errorf("round trip = %v, want %v", got, in)
	}
}

func TestAllowed_ReturnsCopy(t *testing.T) {
	t.Parallel()

	a := Allowed()
	if len(a) != 12 {
		t.Fatalf("len = %d, want 12", len(a))
	}
	a[0] = "mutated"
	if Allowed()[0] == "mutated" {
		t.Error("Allowed exposes the internal slice")
	}
}
