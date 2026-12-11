package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

// A custom Antigravity statusLine command (an inline pipeline or a script) is
// opaque: whether it forwards stdin to `aiu hook agy` is a property of what it
// does, not of how it is spelled. AIU therefore never parses it. When the user
// explicitly asks AIU to enable the hook, AIU runs the command once, the way
// Antigravity would, with a synthetic payload that carries a random nonce. A
// forwarding `aiu hook agy` recognizes the nonce and acknowledges it in AIU's
// config dir instead of ingesting anything. The acknowledgement — not the text
// of the command — is the evidence, and AIU records it as an attestation bound
// to the exact command string. Read-only checks only compare against that
// attestation; they never execute or parse the command.

const (
	// agyProbeField is the payload key a probe uses for its nonce. Real Antigravity
	// payloads never carry it, and AIU versions that predate it see a payload
	// without an email and do nothing.
	agyProbeField = "aiu_probe"

	// AgyProbeEnv is set to "1" in the environment of a probed statusLine command
	// so user scripts can skip side effects during verification.
	AgyProbeEnv = "AIU_AGY_PROBE"
)

// Probe budgets and fallback PATH directories. Variables so tests can isolate
// PATH and shorten timeouts.
var (
	agyProbeTimeout       = 5 * time.Second        // whole probe, including a hung renderer
	agyProbePoll          = 20 * time.Millisecond  // acknowledgement poll interval
	agyProbeKillLag       = 500 * time.Millisecond // WaitDelay for children that hold pipes open
	agyProbeExtraPathDirs = []string{"~/.local/bin", "/opt/homebrew/bin", "/usr/local/bin"}
)

// AgyForwarder attests that AIU ran SettingsPath's custom statusLine Command
// with a probe payload and `aiu hook agy` acknowledged it. It is valid only
// while the configured command string is byte-for-byte identical.
type AgyForwarder struct {
	SettingsPath string `json:"settingsPath"`
	Command      string `json:"command"`
	VerifiedAt   int64  `json:"verifiedAt"`
}

func (c *Config) agyProbeAckFile(nonce string) string {
	return filepath.Join(c.Dir, "agy-probe-"+nonce+".ack")
}

func validAgyProbeNonce(nonce string) bool {
	if len(nonce) != 32 {
		return false
	}
	for _, r := range nonce {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return false
		}
	}
	return true
}

// ackAgyProbe is the hook side of the probe: it only drops an empty marker
// file named by a validated nonce. Malformed nonces are ignored silently so a
// statusLine render never fails because of them.
func (c *Config) ackAgyProbe(nonce string) error {
	if !validAgyProbeNonce(nonce) || c.Dir == "" {
		return nil
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return err
	}
	return os.WriteFile(c.agyProbeAckFile(nonce), nil, 0o600)
}

// agyProbePayload builds a realistic Antigravity statusLine payload carrying the
// probe nonce while deliberately omitting `email` so older `aiu` binaries treat
// it as an unauthenticated silent no-op.
func agyProbePayload(nonce string) ([]byte, error) {
	cwd, _ := os.Getwd()
	resetIn := 5 * time.Hour
	return json.Marshal(map[string]any{
		agyProbeField:     nonce,
		"cwd":             cwd,
		"session_id":      "aiu-probe-" + nonce,
		"conversation_id": "aiu-probe-" + nonce,
		"transcript_path": "",
		"model":           map[string]any{"id": "aiu-probe", "display_name": "aiu probe", "effort": ""},
		"workspace":       map[string]any{"current_dir": cwd, "project_dir": cwd},
		"version":         "0.0.0",
		"product":         "antigravity",
		"plan_tier":       "Pro",
		"quota": map[string]any{
			"gemini-5h": map[string]any{
				"remaining_fraction": 1,
				"reset_time":         time.Now().UTC().Add(resetIn).Format(time.RFC3339),
				"reset_in_seconds":   resetIn.Seconds(),
			},
		},
	})
}

// probeAgyForwarding runs command once as Antigravity would, feeding it a probe
// payload on stdin, and reports whether `aiu hook agy` acknowledged it in this
// config's dir within the probe budget. Output is discarded and the exit
// status is irrelevant: only the acknowledgement counts. Caller cancellation
// returns the context error without recording an attestation.
func (c *Config) probeAgyForwarding(parent context.Context, command string) (bool, error) {
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return false, err
	}
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return false, nil
	}
	nonce := hex.EncodeToString(raw[:])
	ack := c.agyProbeAckFile(nonce)
	payload, err := agyProbePayload(nonce)
	if err != nil {
		return false, nil
	}

	// Register ack removal before process cleanup so LIFO order ensures any
	// probe child group is killed and reaped before the ack file is removed.
	defer os.Remove(ack)
	ctx, cancel := context.WithTimeout(parent, agyProbeTimeout)
	defer cancel()
	cmd := agyStatusLineShell(ctx, command)
	cmd.Stdin = bytes.NewReader(payload)
	cmd.Env = agyProbeEnv(os.Environ(), c.Dir)
	cmd.WaitDelay = agyProbeKillLag
	if err := cmd.Start(); err != nil {
		if perr := parent.Err(); perr != nil {
			return false, perr
		}
		return false, nil
	}
	pid := cmd.Process.Pid
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	defer func() {
		cancel()
		<-exited
		killAgyProbeGroup(pid)
	}()

	acked := func() bool {
		_, err := os.Stat(ack)
		return err == nil
	}
	tick := time.NewTicker(agyProbePoll)
	defer tick.Stop()
	waitExited := exited
	shellDone := false
	var giveUpAt time.Time
	for {
		if err := parent.Err(); err != nil {
			return false, err
		}
		if acked() {
			if err := parent.Err(); err != nil {
				return false, err
			}
			return true, nil
		}
		select {
		case <-ctx.Done():
			if err := parent.Err(); err != nil {
				return false, err
			}
			return acked(), nil
		case <-waitExited:
			waitExited = nil
			shellDone = true
		case <-tick.C:
		}
		// Renderers often background the hook (`( … | aiu hook agy ) &`), so
		// the shell exiting is not the end: wait while anything it started
		// is still alive, then a short grace for anything that escaped.
		if shellDone && giveUpAt.IsZero() && !agyProbeGroupAlive(pid) {
			giveUpAt = time.Now().Add(agyProbeGrace)
		}
		if !giveUpAt.IsZero() && time.Now().After(giveUpAt) {
			if err := parent.Err(); err != nil {
				return false, err
			}
			return acked(), nil
		}
	}
}

// agyProbeEnv pins AIU_CONFIG_DIR to this config, marks AIU_AGY_PROBE=1, and
// appends the running binary's dir (plus common user install dirs on Unix) to
// PATH: AIU.app starts with a minimal GUI PATH where a bare `aiu` would not
// resolve, while appending never shadows the user's own `aiu`.
func agyProbeEnv(env []string, dir string) []string {
	pathKey, path := "PATH", ""
	for _, kv := range env {
		if k, v, _ := strings.Cut(kv, "="); strings.EqualFold(k, "PATH") {
			pathKey, path = k, v
		}
	}
	path = agyProbePath(path)
	out := withoutEnv(withoutEnv(withoutEnv(env, "AIU_CONFIG_DIR"), "PATH"), AgyProbeEnv)
	return append(out, "AIU_CONFIG_DIR="+dir, pathKey+"="+path, AgyProbeEnv+"=1")
}

func agyProbePath(path string) string {
	dirs := filepath.SplitList(path)
	appendUnique := func(dir string) {
		if dir != "" && filepath.IsAbs(dir) && !slices.Contains(dirs, dir) {
			dirs = append(dirs, dir)
		}
	}
	if exe, err := os.Executable(); err == nil {
		appendUnique(filepath.Dir(exe))
	}
	if runtime.GOOS != "windows" {
		home, _ := os.UserHomeDir()
		for _, extra := range agyProbeExtraPathDirs {
			appendUnique(expandAgyProbeHome(extra, home))
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}

func expandAgyProbeHome(p, home string) string {
	if home == "" {
		return p
	}
	if p == "~" {
		return home
	}
	if strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		return filepath.Join(home, p[2:])
	}
	return p
}

func withoutEnv(env []string, key string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if !strings.EqualFold(k, key) {
			out = append(out, kv)
		}
	}
	return out
}

// agyForwardingProven reports whether the attestation matches this exact
// settings file and command string. It never executes anything.
func (c *Config) agyForwardingProven(command string) bool {
	idx, err := c.LoadIndex()
	if err != nil || idx.AgyForwarder == nil {
		return false
	}
	f := idx.AgyForwarder
	return f.SettingsPath == c.AgySettingsFile && f.Command == command
}

// recordAgyForwarding stores (proven) or withdraws (!proven) the attestation
// for command. A proven forwarder is an explicit re-opt-in, so it also clears
// IgnoredAgy exactly as installing the standalone hook does.
func (c *Config) recordAgyForwarding(ctx context.Context, command string, proven bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	return withFileLockContext(ctx, c.indexLockFile(), lockWait, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		idx, err := c.LoadIndex()
		if err != nil {
			return err
		}
		if proven {
			idx.AgyForwarder = &AgyForwarder{SettingsPath: c.AgySettingsFile, Command: command, VerifiedAt: c.now().UnixMilli()}
			idx.IgnoredAgy = nil
			return c.saveIndex(idx)
		}
		if idx.AgyForwarder == nil || idx.AgyForwarder.SettingsPath != c.AgySettingsFile {
			return nil
		}
		idx.AgyForwarder = nil
		return c.saveIndex(idx)
	})
}

// agyStatusLineShell builds the process that runs a statusLine command the way
// Antigravity CLI does. Kept in one place so it can track agy if that changes.
func agyStatusLineShell(ctx context.Context, command string) *exec.Cmd {
	name, args := agyShell()
	cmd := exec.CommandContext(ctx, name, append(args, command)...)
	isolateAgyProbe(cmd)
	return cmd
}
