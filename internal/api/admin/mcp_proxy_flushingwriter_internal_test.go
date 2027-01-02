package admin

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"testing"
)

// failingWriter is an underlying writer on which every write fails.
type failingWriter struct{ err error }

func (f failingWriter) Write([]byte) (int, error) { return 0, f.err }

// TestFlushingWriter_Write drives flushingWriter with prescribed write sizes,
// which a test through the proxy cannot do.
func TestFlushingWriter_Write(t *testing.T) {
	t.Parallel()

	type write struct {
		in      string
		wantN   int
		wantErr error
	}
	tests := []struct {
		name     string
		maxBytes int64
		writes   []write
		wantOut  string
	}{
		{name: "below_limit", maxBytes: 10,
			writes: []write{{in: "abcd", wantN: 4}, {in: "efg", wantN: 3}}, wantOut: "abcdefg"},
		{name: "exact_fit_then_further_write", maxBytes: 8,
			writes: []write{
				{in: "abcd", wantN: 4},
				{in: "efgh", wantN: 4},
				{in: "ij", wantN: 0, wantErr: errStreamMaxBytesExceeded},
			}, wantOut: "abcdefgh"},
		{name: "crossing_write", maxBytes: 6,
			writes: []write{
				{in: "abcd", wantN: 4},
				{in: "efgh", wantN: 2, wantErr: errStreamMaxBytesExceeded},
			}, wantOut: "abcdef"},
		{name: "first_write_over_limit", maxBytes: 3,
			writes: []write{{in: "abcdefgh", wantN: 3, wantErr: errStreamMaxBytesExceeded}}, wantOut: "abc"},
		{name: "unlimited", maxBytes: 0,
			writes: []write{{in: "abcdefgh", wantN: 8}, {in: "ijkl", wantN: 4}}, wantOut: "abcdefghijkl"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var out bytes.Buffer
			fw := &flushingWriter{w: bufio.NewWriter(&out), maxBytes: tc.maxBytes}
			for i, w := range tc.writes {
				n, err := fw.Write([]byte(w.in))
				if n != w.wantN || !errors.Is(err, w.wantErr) {
					t.Fatalf("write %d = (%d, %v), want (%d, %v)", i, n, err, w.wantN, w.wantErr)
				}
			}
			if out.String() != tc.wantOut {
				t.Errorf("underlying writer got %q, want %q", out.String(), tc.wantOut)
			}
		})
	}
}

// TestFlushingWriter_Write_IOErrorWinsOverLimit covers a write that crosses
// the limit while the underlying writer fails.
func TestFlushingWriter_Write_IOErrorWinsOverLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// bufSize decides where the failure surfaces: a buffer smaller than
		// the prefix makes bufio's Write fail, a larger one its Flush.
		bufSize int
	}{
		{name: "write_error", bufSize: 16},
		{name: "flush_error", bufSize: 4096},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			fw := &flushingWriter{w: bufio.NewWriterSize(failingWriter{err: io.ErrClosedPipe}, tc.bufSize), maxBytes: 32}
			_, err := fw.Write(make([]byte, 64))
			if !errors.Is(err, io.ErrClosedPipe) || errors.Is(err, errStreamMaxBytesExceeded) {
				t.Fatalf("err = %v, want %v", err, io.ErrClosedPipe)
			}
		})
	}
}
