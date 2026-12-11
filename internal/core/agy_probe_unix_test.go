//go:build !windows

package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestSetupAgyStatusLineKillsBackgroundChildrenAfterShellExits(t *testing.T) {
	agyProbeSandbox(t, true)
	agyProbeTimeout = 300 * time.Millisecond
	c := newAgyTestConfig(t, time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC))
	pidFile := filepath.Join(t.TempDir(), "bg.pid")
	cmd := `cat >/dev/null; sleep 30 </dev/null >/dev/null 2>&1 & echo $! > "` + pidFile + `"`
	writeAgyStatusLine(t, c, cmd, nil)

	st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || st.Configured || !st.CustomExisting {
		t.Fatalf("unexpected setup result: st=%+v err=%v", st, err)
	}

	raw, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read background pid file: %v", err)
	}
	bgPID, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || bgPID <= 0 {
		t.Fatalf("invalid background pid %q: %v", string(raw), err)
	}
	if err := syscall.Kill(bgPID, 0); err == nil {
		_ = syscall.Kill(bgPID, syscall.SIGKILL)
		t.Fatalf("background child pid %d survived probe exit", bgPID)
	}
	assertNoProbeLeftovers(t, c)
}

func TestSetupAgyStatusLineContextCancellationStopsProbeAndSkipsAttestation(t *testing.T) {
	agyProbeSandbox(t, true)
	c := newAgyTestConfig(t, time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC))
	if err := c.saveIndex(&Index{Version: 1, IgnoredAgy: []string{"ignored@example.com"}}); err != nil {
		t.Fatal(err)
	}
	settings := writeAgyStatusLine(t, c, "sleep 2 && aiu hook agy", nil)

	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(150*time.Millisecond, cancel)
	defer timer.Stop()

	start := time.Now()
	st, err := c.SetupAgyStatusLineContext(ctx, "~/.local/bin/aiu")
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) || st != nil {
		t.Fatalf("expected context.Canceled and nil status, got st=%+v err=%v", st, err)
	}
	if elapsed >= 1500*time.Millisecond {
		t.Fatalf("cancellation took too long: %s", elapsed)
	}
	if hs := c.AgyHookConfigured(); hs.Configured {
		t.Fatalf("cancelled setup must not record attestation: %+v", hs)
	}
	idx, err := c.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if len(idx.IgnoredAgy) != 1 || idx.IgnoredAgy[0] != "ignored@example.com" {
		t.Fatalf("cancelled setup must preserve IgnoredAgy, got %+v", idx.IgnoredAgy)
	}
	if idx.AgyForwarder != nil {
		t.Fatalf("cancelled setup must not write AgyForwarder, got %+v", idx.AgyForwarder)
	}
	assertAgySettingsUnchanged(t, c, settings)
	assertNoProbeLeftovers(t, c)
}
