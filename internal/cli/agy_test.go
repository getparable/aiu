package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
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

	runFrontendOpen := func(o *options, c *core.Config, out *bytes.Buffer) int {
		in, parent := io.Pipe()
		defer func() { _ = in.Close(); _ = parent.Close() }()
		return runFrontend(o, c, in, out)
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

	// 6. Custom statusLine script that already forwards to `aiu hook agy` succeeds cleanly without touching settings.json.
	forwardingScript := filepath.Join(dir, "statusline.sh")
	if err := writeTestFile(forwardingScript, "#!/usr/bin/env bash\ninput=$(cat)\nprintf '%s' \"$input\" | aiu hook agy >/dev/null 2>&1 &\necho ok\n"); err != nil {
		t.Fatal(err)
	}
	forwardingSettings := `{"statusLine":{"type":"command","command":` + mustJSONQuote(t, forwardingScript) + `}}`
	if err := writeTestFile(customCfg.AgySettingsFile, forwardingSettings); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	opts, _ = parse([]string{"add", "--agy"})
	a = &app{cfg: customCfg, opts: opts, stdin: strings.NewReader(""), stdout: &stdout, stderr: &stderr}
	if err := a.add(context.Background()); err != nil {
		t.Fatalf("add --agy with forwarding script failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "already forwards") {
		t.Fatalf("unexpected add --agy output for forwarding script: %q", stdout.String())
	}

	stdout.Reset()
	opts, _ = parse([]string{"frontend", "add", "--provider", "agy", "--contract-version", "1"})
	if code := runFrontendOpen(opts, customCfg, &stdout); code != 0 {
		t.Fatalf("frontend add --provider agy with forwarding script exited %d: %s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), `"ok":true`) {
		t.Fatalf("expected ok result from frontend add with forwarding script, got: %s", stdout.String())
	}
}

func mustJSONQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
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
