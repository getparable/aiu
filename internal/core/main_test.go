package core

import (
	"io"
	"os"
	"testing"
	"time"
)

// No test may touch the developer's real Claude Code login: every read of it
// is a Keychain prompt, and every write replaces their session.
func TestMain(m *testing.M) {
	if os.Getenv("AIU_CORE_FAKE_AIU") == "1" {
		os.Exit(fakeAiuHook(os.Args[1:]))
	}
	_ = os.Setenv("AIU_CLAUDE_SERVICE", "aiu-test-never-real")
	os.Exit(m.Run())
}

// fakeAiuHook lets the test binary stand in for an installed `aiu` so
// statusLine probe tests exercise a real `aiu hook agy` ingest path.
func fakeAiuHook(args []string) int {
	if len(args) != 2 || args[0] != "hook" || args[1] != "agy" {
		return 2
	}
	data, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return 1
	}
	c := &Config{Dir: os.Getenv("AIU_CONFIG_DIR"), Now: time.Now, Warn: func(string) {}, Info: func(string) {}}
	if _, err := c.IngestAgyStatusLine(data, ""); err != nil {
		return 1
	}
	return 0
}
