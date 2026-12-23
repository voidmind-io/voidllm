package model

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
)

// quantizedOps are the operator types of a dynamically quantized model as they
// are encoded in an ONNX file: field 4 (op_type) of a node, its length and the
// name. The GPU provider has no kernels for them, so ONNX Runtime runs these
// nodes on the CPU without saying so.
var quantizedOps = [][]byte{
	encodedOp("DynamicQuantizeLinear"),
	encodedOp("MatMulInteger"),
	encodedOp("DynamicQuantizeLSTM"),
}

// encodedOp returns the protobuf encoding of an operator type shorter than 128
// bytes.
func encodedOp(name string) []byte {
	return append([]byte{0x22, byte(len(name))}, name...)
}

// quantizedReadSize is how much of a model file is in memory at once.
const quantizedReadSize = 64 << 10

// Quantized reports whether the ONNX file at path has dynamically quantized
// operators. It reads the file in pieces, never as a whole. External weight
// files hold no operators and are not read.
func Quantized(path string) (found bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, fmt.Errorf("open model file: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close model file: %w", cerr))
		}
	}()
	return scanQuantized(f, quantizedReadSize)
}

// scanQuantized searches r for the quantized operators, also across the
// boundaries of reads of at most readSize bytes.
func scanQuantized(r io.Reader, readSize int) (bool, error) {
	keep := 0
	for _, op := range quantizedOps {
		keep = max(keep, len(op)-1)
	}
	buf := make([]byte, keep+readSize)
	have := 0
	for {
		n, err := r.Read(buf[have:])
		have += n
		for _, op := range quantizedOps {
			if bytes.Contains(buf[:have], op) {
				return true, nil
			}
		}
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read model file: %w", err)
		}
		tail := min(keep, have)
		copy(buf, buf[have-tail:have])
		have = tail
	}
}
