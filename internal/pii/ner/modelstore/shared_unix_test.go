//go:build unix

package modelstore

import (
	"os"
	"path/filepath"
	"testing"
)

// A mounted volume of a container is writable by its group or by everyone.
func TestPrepareCacheDirBelowASharedParent(t *testing.T) {
	for _, mode := range []os.FileMode{0o770, 0o777} {
		volume := filepath.Join(t.TempDir(), "volume")
		if err := os.Mkdir(volume, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(volume, mode); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(volume, "models")
		if _, err := prepareCacheDir(dir, false); err == nil {
			t.Errorf("%o: the default must refuse", mode)
		}
		if _, err := prepareCacheDir(dir, true); err != nil {
			t.Errorf("%o: %v", mode, err)
		}
		// The cache directory itself stays private.
		if err := os.Chmod(dir, 0o770); err != nil {
			t.Fatal(err)
		}
		if _, err := prepareCacheDir(dir, true); err == nil {
			t.Errorf("%o: a group writable cache directory must be refused", mode)
		}
	}
}
