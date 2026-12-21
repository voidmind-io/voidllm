package ner

import (
	"fmt"
	"os"
	"testing"

	"github.com/voidmind-io/voidllm/internal/pii/ner/nertest"
)

// fakeHelper is the path of the fake helper binary built for this package.
var fakeHelper string

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	// The child process of TestProxyEnvironment needs no helper binary.
	if os.Getenv(proxyChildEnv) != "" {
		return m.Run()
	}
	dir, err := os.MkdirTemp("", "ner-fake-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "tempdir:", err)
		return 1
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintln(os.Stderr, "cleanup:", err)
		}
	}()
	fakeHelper, err = nertest.BuildFakeHelper(dir)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return m.Run()
}
