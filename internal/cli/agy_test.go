package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/getparable/aiu/internal/core"
)

func TestAgyCLIHookAndStatus(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	dir := t.TempDir()
	cfg := &core.Config{
		Dir:             filepath.Join(dir, "aiu"),
		AgySettingsFile: filepath.Join(dir, "antigravity-cli", "settings.json"),
		Now:             func() time.Time { return now },
		Warn:            func(string) {},
		Info:            func(string) {},
	}

	// 1. `aiu add --agy` configures settings.json.
	t.Setenv("AIU_HOOK_BIN", "~/.local/bin/aiu")
	opts, err := parse([]string{"add", "--agy"})
	if err != nil {
		t.Fatalf("parse add --agy: %v", err)
	}
	var stdout, stderr bytes.Buffer
	a := &app{cfg: cfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := a.add(context.Background()); err != nil {
		t.Fatalf("add --agy failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "statusLine hook") {
		t.Fatalf("unexpected add --agy output: %q", stdout.String())
	}

	// 2. `aiu hook agy` ingests stdin JSON silently (zero stdout).
	stdout.Reset()
	opts, err = parse([]string{"hook", "agy"})
	if err != nil {
		t.Fatalf("parse hook agy: %v", err)
	}
	resetAt := now.Add(7 * 24 * time.Hour).Format(time.RFC3339)
	stdinJSON := `{"product":"antigravity","email":"user@gmail.com","plan_tier":"Pro","quota":{"gemini-weekly":{"remaining_fraction":0.8,"reset_time":"` + resetAt + `"}}}`
	a = &app{cfg: cfg, opts: opts, stdin: strings.NewReader(stdinJSON), stdout: &stdout, stderr: &stderr}
	if err := a.hook(context.Background()); err != nil {
		t.Fatalf("hook agy failed: %v", err)
	}
	if stdout.Len() != 0 {
		t.Fatalf("hook agy must not print to stdout, got %q", stdout.String())
	}

	// 3. `aiu --agy --json` returns the tracked account as read-only.
	stdout.Reset()
	opts, err = parse([]string{"--agy", "--json"})
	if err != nil {
		t.Fatalf("parse --agy --json: %v", err)
	}
	a = &app{cfg: cfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := a.status(context.Background()); err != nil {
		t.Fatalf("status --agy --json failed: %v", err)
	}
	var rows []jsonAccount
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil {
		t.Fatalf("decode status json: %v\n%s", err, stdout.String())
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 row, got %d", len(rows))
	}
	row := rows[0]
	if row.Provider != core.Antigravity || row.Email != "user@gmail.com" || !row.ReadOnly || row.CanSwitch || row.Tier != "Google AI Pro" {
		t.Fatalf("unexpected json row: %+v", row)
	}
	if len(row.Windows) != 1 || row.Windows[0].Label != "7d Gemini" || row.Windows[0].Percent != 20 {
		t.Fatalf("unexpected windows: %+v", row.Windows)
	}

	// 4. `aiu frontend add --provider agy --contract-version 1` succeeds cleanly.
	stdout.Reset()
	opts, err = parse([]string{"frontend", "add", "--provider", "agy", "--contract-version", "1"})
	if err != nil {
		t.Fatalf("parse frontend add: %v", err)
	}
	code := runFrontendOpen(opts, cfg, &stdout)
	if code != 0 {
		t.Fatalf("frontend add --provider agy exited %d: %s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), `"ok":true`) {
		t.Fatalf("expected ok result from frontend add, got: %s", stdout.String())
	}

	// 5. Custom statusLine conflict returns an error so Mac app surfaces the conflict.
	// Setup probes custom commands by running them; keep that off the real HOME.
	agyCLIProbeSandbox(t, false)
	customCfg := &core.Config{
		Dir:             filepath.Join(dir, "aiu-custom"),
		AgySettingsFile: filepath.Join(dir, "custom-settings.json"),
		Now:             func() time.Time { return now },
		Warn:            func(string) {},
		Info:            func(string) {},
	}
	if err := writeTestFile(customCfg.AgySettingsFile, `{"statusLine":{"type":"command","command":"~/my-statusline.sh"}}`); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	opts, _ = parse([]string{"add", "--agy"})
	a = &app{cfg: customCfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := a.add(context.Background()); err == nil || !strings.Contains(err.Error(), "custom statusLine") {
		t.Fatalf("expected custom statusLine conflict error, got %v", err)
	}
}

func TestAgyCLILoginProfileAndList(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	dir := t.TempDir()
	resetAt := now.Add(4 * time.Hour).Format(time.RFC3339)

	var gotLoginArgs []string
	cfg := &core.Config{
		Dir:             filepath.Join(dir, "aiu"),
		AgySettingsFile: filepath.Join(dir, "antigravity-cli", "settings.json"),
		Now:             func() time.Time { return now },
		Warn:            func(string) {},
		Info:            func(string) {},
		RunAgy: func(_ context.Context, _ string, args []string, _ core.AgyExecIO) ([]byte, error) {
			switch {
			case len(args) >= 1 && args[0] == "login" && (len(args) == 1 || args[1] != "--status"):
				gotLoginArgs = append([]string(nil), args...)
				return nil, nil
			case len(args) == 2 && args[0] == "login" && args[1] == "--status":
				return []byte("Signed in as second@gmail.com (Google OAuth).\n"), nil
			case len(args) == 2 && args[0] == "usage" && args[1] == "--json":
				return []byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[{"id":"gemini-5h","window":"5h","remaining_fraction":0.7,"reset_time":"` + resetAt + `"}]}]}}}`), nil
			default:
				return nil, os.ErrInvalid
			}
		},
	}

	opts, err := parse([]string{"login", "--agy", "--label", "secondary", "--no-open"})
	if err != nil {
		t.Fatalf("parse login --agy: %v", err)
	}
	var stdout, stderr bytes.Buffer
	a := &app{cfg: cfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := a.login(context.Background()); err != nil {
		t.Fatalf("login --agy failed: %v", err)
	}
	if len(gotLoginArgs) != 2 || gotLoginArgs[0] != "login" || gotLoginArgs[1] != "--no-browser" {
		t.Fatalf("expected agy login --no-browser, got %v", gotLoginArgs)
	}
	if !strings.Contains(stdout.String(), "second@gmail.com") || !strings.Contains(stdout.String(), "isolated agy profile") {
		t.Fatalf("unexpected login --agy output: %q", stdout.String())
	}

	// `aiu --agy --json` returns the profile-backed account with live windows.
	stdout.Reset()
	opts, _ = parse([]string{"--agy", "--json"})
	a = &app{cfg: cfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := a.status(context.Background()); err != nil {
		t.Fatalf("status --agy --json failed: %v", err)
	}
	var rows []jsonAccount
	if err := json.Unmarshal(stdout.Bytes(), &rows); err != nil {
		t.Fatalf("decode json: %v\n%s", err, stdout.String())
	}
	if len(rows) != 1 || rows[0].Email != "second@gmail.com" || rows[0].Label != "secondary" || len(rows[0].Windows) != 1 || rows[0].Windows[0].Percent != 30 {
		t.Fatalf("unexpected rows: %+v", rows)
	}

	// `aiu list --agy` identifies the account as profile-backed.
	stdout.Reset()
	opts, _ = parse([]string{"list", "--agy"})
	a = &app{cfg: cfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := a.list(context.Background()); err != nil {
		t.Fatalf("list --agy failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "via agy profile") {
		t.Fatalf("expected 'via agy profile' in list output, got %q", stdout.String())
	}
}

func TestResolveAiuHookBinaryPrefersUpgradeStablePath(t *testing.T) {
	cellarExe := "/opt/homebrew/Cellar/aiu/0.4.0/AIU.app/Contents/MacOS/aiu"
	got := resolveAiuHookBinaryFrom("/Users/dev", cellarExe, func(p string) bool {
		return filepath.ToSlash(p) == "/opt/homebrew/bin/aiu"
	})
	if filepath.ToSlash(got) != "/opt/homebrew/bin/aiu" {
		t.Fatalf("resolveAiuHookBinaryFrom(Cellar) = %q, want /opt/homebrew/bin/aiu", got)
	}

	gotLocal := resolveAiuHookBinaryFrom("/Users/dev", cellarExe, func(p string) bool {
		s := filepath.ToSlash(p)
		return s == "/Users/dev/.local/bin/aiu" || s == "/opt/homebrew/bin/aiu"
	})
	if gotLocal != "~/.local/bin/aiu" {
		t.Fatalf("resolveAiuHookBinaryFrom(.local/bin) = %q, want ~/.local/bin/aiu", gotLocal)
	}
}

func writeTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0o600)
}

// runFrontendOpen runs a frontend command with stdin held open, as AIU.app
// does, so EOF never cancels the command mid-flight.
func runFrontendOpen(opts *options, cfg *core.Config, out io.Writer) int {
	in, parent := io.Pipe()
	defer parent.Close()
	return runFrontend(opts, cfg, in, out)
}

// agyCLIProbeSandbox points HOME and PATH at a temp dir; with withAiu, `aiu`
// on that PATH re-executes this test binary as the real CLI. Returns HOME.
func agyCLIProbeSandbox(t *testing.T, withAiu bool) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if runtime.GOOS == "windows" {
		if withAiu {
			t.Skip("probe fixtures are POSIX shell scripts")
		}
		return home
	}
	bin := filepath.Join(home, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin"+string(os.PathListSeparator)+"/bin")
	if withAiu {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		writeCLIExecutable(t, filepath.Join(bin, "aiu"), "#!/bin/sh\nAIU_CLI_FAKE_AIU=1 exec '"+exe+"' \"$@\"\n")
	}
	return home
}

func writeCLIExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

// The forwarding statusline script from the bug report, verbatim.
const agyCLIForwardingScript = `#!/usr/bin/env bash
input=$(cat)
for _aiu in "$HOME/.local/bin/aiu" "$(command -v aiu 2>/dev/null)"; do
  if [ -n "$_aiu" ] && [ -x "$_aiu" ]; then
    (printf '%s' "$input" | "$_aiu" hook agy >/dev/null 2>&1) </dev/null >/dev/null 2>&1 &
    break
  fi
done
echo "custom statusline"
`

func TestAgyCLICustomStatusLineForwarder(t *testing.T) {
	home := agyCLIProbeSandbox(t, true)
	writeCLIExecutable(t, filepath.Join(home, ".gemini", "antigravity-cli", "statusline.sh"), agyCLIForwardingScript)
	now := time.Now().UTC().Truncate(time.Second)
	dir := t.TempDir()
	newCfg := func(name, command string, enabled *bool) (*core.Config, string) {
		cfg := &core.Config{
			Dir:             filepath.Join(dir, name, "aiu"),
			AgySettingsFile: filepath.Join(dir, name, "settings.json"),
			Now:             func() time.Time { return now },
			Warn:            func(string) {},
			Info:            func(string) {},
		}
		sl := map[string]any{"type": "command", "command": command}
		if enabled != nil {
			sl["enabled"] = *enabled
		}
		raw, err := json.Marshal(map[string]any{"statusLine": sl})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(cfg.AgySettingsFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeTestFile(cfg.AgySettingsFile, string(raw)); err != nil {
			t.Fatal(err)
		}
		return cfg, string(raw)
	}
	unchanged := func(cfg *core.Config, want string) {
		t.Helper()
		got, err := os.ReadFile(cfg.AgySettingsFile)
		if err != nil || string(got) != want {
			t.Fatalf("settings.json was modified (%v):\n%s", err, got)
		}
	}
	runCmd := func(cfg *core.Config, argv ...string) (string, error) {
		t.Helper()
		opts, err := parse(argv)
		if err != nil {
			t.Fatalf("parse %v: %v", argv, err)
		}
		var stdout, stderr bytes.Buffer
		a := &app{cfg: cfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
		if argv[0] == "add" {
			err = a.add(context.Background())
		} else {
			err = a.sync(context.Background())
		}
		return stdout.String(), err
	}
	frontendAdd := func(cfg *core.Config) (int, string) {
		t.Helper()
		opts, err := parse([]string{"frontend", "add", "--provider", "agy", "--contract-version", "1"})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		code := runFrontendOpen(opts, cfg, &out)
		return code, out.String()
	}

	// Before verification, sync reports the custom command is not yet verified.
	cfg, settings := newCfg("forwarder", "~/.gemini/antigravity-cli/statusline.sh", nil)
	out, err := runCmd(cfg, "sync", "--agy")
	if err != nil || !strings.Contains(out, "not verified") {
		t.Fatalf("sync --agy before verification: %v\n%s", err, out)
	}

	// A script that forwards to `aiu hook agy` is accepted everywhere, untouched.
	out, err = runCmd(cfg, "add", "--agy")
	if err != nil || !strings.Contains(out, "already forwards") {
		t.Fatalf("add --agy with forwarding script: %v\n%s", err, out)
	}
	unchanged(cfg, settings)
	if code, out := frontendAdd(cfg); code != 0 || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("frontend add with forwarding script exited %d: %s", code, out)
	}
	unchanged(cfg, settings)
	out, err = runCmd(cfg, "sync", "--agy")
	if err != nil || !strings.Contains(out, "statusLine hook is enabled") {
		t.Fatalf("sync --agy with forwarding script: %v\n%s", err, out)
	}
	if _, err := cfg.IngestAgyStatusLine([]byte(`{"email":"user@gmail.com","plan_tier":"Pro"}`), ""); err != nil {
		t.Fatal(err)
	}
	out, err = runCmd(cfg, "sync", "--agy")
	if err != nil || !strings.Contains(out, "user@gmail.com is tracked via agy statusLine") {
		t.Fatalf("sync --agy after a reading: %v\n%s", err, out)
	}

	// An inline pipeline that forwards is accepted the same way.
	writeCLIExecutable(t, filepath.Join(home, ".gemini", "antigravity-cli", "custom.sh"), "#!/bin/sh\ncat >/dev/null\necho custom\n")
	cfg, settings = newCfg("tee", "tee >(aiu hook agy) | ~/.gemini/antigravity-cli/custom.sh", nil)
	if out, err := runCmd(cfg, "add", "--agy"); err != nil {
		t.Fatalf("add --agy with forwarding pipeline: %v\n%s", err, out)
	}
	unchanged(cfg, settings)

	// Text that merely mentions the hook still conflicts, with the wrapper snippet.
	cfg, settings = newCfg("decoy", "echo 'aiu hook agy'", nil)
	out, err = runCmd(cfg, "add", "--agy")
	if err == nil || !strings.Contains(err.Error(), "custom statusLine") || !strings.Contains(out, "input=$(cat)") {
		t.Fatalf("expected conflict with snippet, got %v\n%s", err, out)
	}
	if code, out := frontendAdd(cfg); code == 0 || !strings.Contains(out, "custom statusLine") {
		t.Fatalf("frontend add with decoy should fail, exited %d: %s", code, out)
	}
	unchanged(cfg, settings)

	// A disabled forwarder is reported, never enabled or run.
	off := false
	cfg, settings = newCfg("disabled", "~/.gemini/antigravity-cli/statusline.sh", &off)
	if _, err := runCmd(cfg, "add", "--agy"); err == nil || !strings.Contains(err.Error(), "disabled") {
		t.Fatalf("expected disabled custom statusLine error, got %v", err)
	}
	if code, out := frontendAdd(cfg); code == 0 || !strings.Contains(out, "disabled") {
		t.Fatalf("frontend add with disabled hook should fail, exited %d: %s", code, out)
	}
	out, err = runCmd(cfg, "sync", "--agy")
	if err != nil || !strings.Contains(out, "disabled") {
		t.Fatalf("sync --agy with disabled hook: %v\n%s", err, out)
	}
	unchanged(cfg, settings)
	if cfg.AgyHookConfigured().Configured {
		t.Fatal("disabled custom statusLine must report Configured=false")
	}
}

func TestAgyCLIFrontendAddCancelDuringProbe(t *testing.T) {
	agyCLIProbeSandbox(t, true)
	dir := t.TempDir()
	cfg := &core.Config{
		Dir:             filepath.Join(dir, "aiu"),
		AgySettingsFile: filepath.Join(dir, "settings.json"),
		Now:             func() time.Time { return time.Now().UTC() },
		Warn:            func(string) {},
		Info:            func(string) {},
	}
	if err := os.MkdirAll(filepath.Dir(cfg.AgySettingsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := writeTestFile(cfg.AgySettingsFile, `{"statusLine":{"type":"command","command":"sleep 2 && aiu hook agy"}}`); err != nil {
		t.Fatal(err)
	}
	opts, err := parse([]string{"frontend", "add", "--provider", "agy", "--contract-version", "1"})
	if err != nil {
		t.Fatal(err)
	}
	in, parent := io.Pipe()
	defer func() { _ = in.Close(); _ = parent.Close() }()
	timer := time.AfterFunc(150*time.Millisecond, func() {
		_, _ = io.WriteString(parent, "{\"cancel\":true}\n")
	})
	defer timer.Stop()

	var out bytes.Buffer
	start := time.Now()
	code := runFrontend(opts, cfg, in, &out)
	elapsed := time.Since(start)
	if code != 130 {
		t.Fatalf("expected cancelled exit code 130, got %d: %s", code, out.String())
	}
	if !strings.Contains(out.String(), `"cancelled":true`) || strings.Contains(out.String(), `"ok":true`) {
		t.Fatalf("unexpected cancelled frontend output: %s", out.String())
	}
	if elapsed >= 1500*time.Millisecond {
		t.Fatalf("cancelled frontend probe took too long: %s", elapsed)
	}
	if cfg.AgyHookConfigured().Configured {
		t.Fatal("cancelled frontend probe must not attest custom command")
	}
}
