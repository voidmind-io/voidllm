//go:build cgo && ORT

package model

import (
	"errors"
	"fmt"

	"github.com/ebitengine/purego"
)

// cudnnNames are the names ONNX Runtime finds the cuDNN library under.
var cudnnNames = []string{"libcudnn.so.9", "libcudnn.so"}

// checkCuDNN loads the cuDNN library. ONNX Runtime adds its CUDA provider
// without it and only misses it when a session needs it, which would be after
// a model was downloaded.
func checkCuDNN() error {
	var errs []error
	for _, name := range cudnnNames {
		handle, err := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := purego.Dlclose(handle); err != nil {
			return fmt.Errorf("close cudnn: %w", err)
		}
		return nil
	}
	return fmt.Errorf("load cudnn: %w", errors.Join(errs...))
}
