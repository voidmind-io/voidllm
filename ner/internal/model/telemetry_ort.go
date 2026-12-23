//go:build cgo && ORT

package model

// #include <stdlib.h>
import "C"

import (
	"errors"
	"fmt"
	"os"
	"unsafe"
)

// telemetryEnv is the only switch that keeps the official ONNX Runtime builds
// from setting up Microsoft's telemetry. The runtime reads it once, while its
// environment is created; turning events off afterwards, as hugot does, is too
// late, because a start event is queued by then and later uploaded.
const telemetryEnv = "ORT_DISABLE_TELEMETRY"

// cGetenv reads the environment as the runtime library sees it.
func cGetenv(name string) string {
	n := C.CString(name)
	defer C.free(unsafe.Pointer(n))
	p := C.getenv(n)
	if p == nil {
		return ""
	}
	return C.GoString(p)
}

// DisableRuntimeTelemetry sets ORT_DISABLE_TELEMETRY=1 in this process,
// whatever it held before, and confirms that the C library returns it. It must
// succeed before the ONNX Runtime library is loaded.
func DisableRuntimeTelemetry() error {
	// Nothing to write once it is set: setenv must not run while threads of an
	// earlier runtime session may read the environment.
	if cGetenv(telemetryEnv) == "1" {
		return nil
	}
	if err := os.Setenv(telemetryEnv, "1"); err != nil {
		return fmt.Errorf("disable onnx runtime telemetry: %w", err)
	}
	if cGetenv(telemetryEnv) != "1" {
		return errors.New("disable onnx runtime telemetry: the C environment did not take the value")
	}
	return nil
}
