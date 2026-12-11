package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func newAgyTestConfig(t *testing.T, now time.Time) *Config {
	t.Helper()
	dir := t.TempDir()
	return &Config{
		Dir:             filepath.Join(dir, "aiu"),
		AgySettingsFile: filepath.Join(dir, "antigravity-cli", "settings.json"),
		Now:             func() time.Time { return now },
		Warn:            func(string) {},
		Info:            func(string) {},
	}
}

func TestIngestAgyStatusLineAndCollect(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)

	// Unauthenticated / API-key payload (no email) is a silent no-op.
	if saved, err := c.IngestAgyStatusLine([]byte(`{"product":"antigravity","agent_state":"idle"}`), ""); err != nil || saved != nil {
		t.Fatalf("expected silent no-op for empty email, got saved=%v err=%v", saved, err)
	}

	payload := []byte(`{
		"product": "antigravity",
		"email": "dev@example.com",
		"plan_tier": "Pro",
		"quota": {
			"gemini-weekly": {
				"remaining_fraction": 0.9378,
				"reset_time": "2026-11-28T07:50:32Z",
				"reset_in_seconds": 496232
			},
			"gemini-5h": {
				"remaining_fraction": 0.65,
				"reset_time": "2026-11-22T18:00:00Z",
				"reset_in_seconds": 14400
			},
			"claude-weekly": {
				"remaining_fraction": 0.5,
				"reset_time": "2026-11-28T07:50:32Z"
			},
			"ai-credits": {
				"remaining_amount": 42
			}
		}
	}`)

	saved, err := c.IngestAgyStatusLine(payload, "")
	if err != nil {
		t.Fatalf("IngestAgyStatusLine failed: %v", err)
	}
	if !saved.IsNew || saved.Record.Provider != Antigravity || saved.Record.Email != "dev@example.com" || saved.Record.Label != "dev" {
		t.Fatalf("unexpected saved account: %+v", saved)
	}
	// Passive provider must never create a token store file.
	if _, err := os.Stat(c.fileStore()); !os.IsNotExist(err) {
		t.Fatalf("passive Antigravity ingest should not create tokens.json")
	}

	// Empty-quota heartbeat (e.g. during initializing) preserves previously captured usage.
	if _, err := c.IngestAgyStatusLine([]byte(`{"product":"antigravity","email":"dev@example.com","plan_tier":"Ultra"}`), ""); err != nil {
		t.Fatalf("second ingest failed: %v", err)
	}

	snap, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(snap.Results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(snap.Results))
	}
	res := snap.Results[0]
	if !res.Active || res.Err != "" || res.NeedsLogin || res.Stale != "" {
		t.Fatalf("unexpected result flags: active=%v err=%q needsLogin=%v stale=%q", res.Active, res.Err, res.NeedsLogin, res.Stale)
	}
	if !res.Record.IsReadOnly() {
		t.Fatalf("expected Antigravity record to be read-only")
	}
	if got := TierLabel(res.Record); got != "Google AI Ultra" {
		t.Fatalf("TierLabel = %q, want Google AI Ultra", got)
	}
	if health := HealthOf(res, now); health.State != "ok" {
		t.Fatalf("HealthOf = %+v, want ok", health)
	}

	ws := NormalizeWindows(res.Usage, now)
	if len(ws) != 3 {
		t.Fatalf("expected 3 percentage windows (excluding ai-credits), got %d: %+v", len(ws), ws)
	}
	if ws[0].Group != "session" || ws[0].Label != "5h Gemini" || ws[0].Percent != 35 {
		t.Fatalf("unexpected first window: %+v", ws[0])
	}
	if ws[1].Group != "weekly" || ws[1].Label != "7d Gemini" || ws[1].Percent != 6.22 {
		t.Fatalf("unexpected second window: %+v", ws[1])
	}
	if ws[2].Group != "weekly" || ws[2].Label != "7d Claude" || ws[2].Percent != 50 {
		t.Fatalf("unexpected third window: %+v", ws[2])
	}

	credits := AgyCreditsOf(res.Usage)
	if len(credits) != 1 || credits[0].Label != "AI credits" || credits[0].Remaining != 42 {
		t.Fatalf("unexpected credits: %+v", credits)
	}

	// Advance time past the 5h reset_time: that window rolls over to 0% and Collect marks stale.
	later := now.Add(5 * time.Hour)
	c.Now = func() time.Time { return later }
	snap2, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect after rollover failed: %v", err)
	}
	if !strings.Contains(snap2.Results[0].Stale, "window reset") {
		t.Fatalf("expected rollover stale note, got %q", snap2.Results[0].Stale)
	}
	ws2 := NormalizeWindows(snap2.Results[0].Usage, later)
	if ws2[0].Percent != 0 || ws2[0].ResetsAt != "" {
		t.Fatalf("expected rolled-over 5h window to show 0%% with empty resetsAt, got %+v", ws2[0])
	}
	if ws2[1].Percent != 6.22 {
		t.Fatalf("expected weekly window to keep 6.22%%, got %+v", ws2[1])
	}
}

func TestAgyPassiveGuardsAndLookup(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)

	_, err := c.IngestAgyStatusLine([]byte(`{
		"email": "personal@gmail.com",
		"plan_tier": "Pro",
		"quota": {"gemini-5h": {"remaining_fraction": 0.2, "reset_in_seconds": 3600, "disabled": true}}
	}`), "personal")
	if err != nil {
		t.Fatalf("ingest failed: %v", err)
	}

	// agy: and antigravity: prefixes both resolve.
	for _, sel := range []string{"agy:personal", "antigravity:personal@gmail.com", "agy:personal@gmail.com#"} {
		if _, entry, err := c.FindAccount(sel, ""); err != nil || entry.Provider != Antigravity {
			t.Fatalf("FindAccount(%q) = %+v, %v", sel, entry, err)
		}
	}

	// Login and switch are refused cleanly (ToS-safe read-only provider).
	if _, err := c.BeginLogin(LoginOptions{Provider: Antigravity}); err == nil || !strings.Contains(err.Error(), "statusLine") {
		t.Fatalf("expected BeginLogin refusal, got %v", err)
	}
	if _, err := c.SwitchAccount(context.Background(), "agy:personal", ""); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("expected SwitchAccount refusal, got %v", err)
	}

	// Disabled bucket reports severity "locked" and reset_in_seconds derives resetsAt.
	snap, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	ws := NormalizeWindows(snap.Results[0].Usage, now)
	if len(ws) != 1 || ws[0].Severity != "locked" || ws[0].ResetsAt != "2026-11-22T15:00:00Z" {
		t.Fatalf("unexpected disabled/reset_in_seconds window: %+v", ws)
	}

	// Removing cleans index, cache, and active marker, and prevents subsequent
	// statusLine heartbeats from recreating the account until re-opted-in.
	if _, err := c.RemoveAccount("agy:personal", ""); err != nil {
		t.Fatalf("RemoveAccount failed: %v", err)
	}
	if got := c.AgyActiveEmail(); got != "" {
		t.Fatalf("expected active email cleared after removal, got %q", got)
	}
	if saved, err := c.IngestAgyStatusLine([]byte(`{"email":"personal@gmail.com","plan_tier":"Pro","quota":{"gemini-5h":{"remaining_fraction":0.5}}}`), ""); err != nil || saved != nil {
		t.Fatalf("expected removed account to stay ignored on heartbeat, got saved=%v err=%v", saved, err)
	}
	if idx, err := c.LoadIndex(); err != nil || len(idx.Accounts) != 0 {
		t.Fatalf("expected removed account not to be recreated, got idx=%+v err=%v", idx, err)
	}
	// Running SetupAgyStatusLine (`aiu add --agy`) clears the ignore list so tracking resumes.
	if _, err := c.SetupAgyStatusLine("~/.local/bin/aiu"); err != nil {
		t.Fatalf("SetupAgyStatusLine re-opt-in failed: %v", err)
	}
	if saved, err := c.IngestAgyStatusLine([]byte(`{"email":"personal@gmail.com","plan_tier":"Pro","quota":{"gemini-5h":{"remaining_fraction":0.5}}}`), ""); err != nil || saved == nil || !saved.IsNew {
		t.Fatalf("expected account to be tracked again after SetupAgyStatusLine, got saved=%+v err=%v", saved, err)
	}
}

func TestSetupAgyStatusLine(t *testing.T) {
	agyProbeSandbox(t, false)
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)

	// Preserve existing user settings when installing the hook.
	if err := os.MkdirAll(filepath.Dir(c.AgySettingsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	initial := "{\n  \"colorScheme\": \"tokyo night\",\n  \"allowNonWorkspaceAccess\": true\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil {
		t.Fatalf("SetupAgyStatusLine failed: %v", err)
	}
	if !st.Configured || st.AlreadyConfigured || st.CustomExisting {
		t.Fatalf("unexpected status on first setup: %+v", st)
	}

	raw, err := os.ReadFile(c.AgySettingsFile)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("invalid settings.json written: %v", err)
	}
	if doc["colorScheme"] != "tokyo night" || doc["allowNonWorkspaceAccess"] != true {
		t.Fatalf("existing settings keys lost: %+v", doc)
	}
	sl := obj(doc["statusLine"])
	if sl["type"] != "command" || sl["command"] != "~/.local/bin/aiu hook agy" || sl["stack_with_default"] != true {
		t.Fatalf("unexpected statusLine block: %+v", sl)
	}

	// Re-running is idempotent.
	st2, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || !st2.Configured || !st2.AlreadyConfigured {
		t.Fatalf("expected AlreadyConfigured on repeat setup, got %+v, %v", st2, err)
	}

	// Custom non-AIU statusLine is never clobbered.
	custom := "{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"~/.gemini/antigravity-cli/custom.sh\"\n  }\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(custom), 0o600); err != nil {
		t.Fatal(err)
	}
	st3, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || !st3.CustomExisting || st3.Configured {
		t.Fatalf("expected CustomExisting without overwrite, got %+v, %v", st3, err)
	}
	after, _ := os.ReadFile(c.AgySettingsFile)
	if string(after) != custom {
		t.Fatalf("custom settings.json was modified:\n%s", string(after))
	}

	// A wrapper/pipeline naming `aiu hook agy` is preserved, and is not
	// reported configured when that hook cannot actually be reached.
	wrapped := "{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"tee >(aiu hook agy) | ~/.gemini/antigravity-cli/custom.sh\"\n  }\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(wrapped), 0o600); err != nil {
		t.Fatal(err)
	}
	st4, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || !st4.CustomExisting || st4.Configured {
		t.Fatalf("expected wrapped command treated as CustomExisting, got %+v, %v", st4, err)
	}
	afterWrapped, _ := os.ReadFile(c.AgySettingsFile)
	if string(afterWrapped) != wrapped {
		t.Fatalf("wrapped custom statusLine was modified:\n%s", string(afterWrapped))
	}
}

func holdTestLock(t *testing.T, path string) func() {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := tryPlatformLock(f); err != nil {
		f.Close()
		t.Fatalf("acquire test lock %s: %v", path, err)
	}
	return func() {
		unlockPlatformLock(f)
		f.Close()
	}
}

func TestIngestAgyStatusLineDebounceAndLockContention(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)

	payload := func(frac float64, resetIn int) []byte {
		return []byte(`{
			"product": "antigravity",
			"email": "dev@example.com",
			"plan_tier": "Pro",
			"quota": {
				"gemini-5h": {
					"remaining_fraction": ` + jsonNumber(frac) + `,
					"reset_time": "2026-11-22T18:00:00Z",
					"reset_in_seconds": ` + jsonNumber(float64(resetIn)) + `
				}
			}
		}`)
	}

	if _, err := c.IngestAgyStatusLine(payload(0.65, 14400), ""); err != nil {
		t.Fatalf("initial ingest failed: %v", err)
	}
	key := storeKey(Antigravity, "dev@example.com", "")
	firstFetchedAt := c.readCache()[key].FetchedAt

	// 2s later with the same quota (only fetched_at and reset_in_seconds ticking):
	// fast path skips cache.lock and avoids rewriting cache.json.
	c.Now = func() time.Time { return now.Add(2 * time.Second) }
	releaseCache := holdTestLock(t, c.lockFile())
	start := time.Now()
	if _, err := c.IngestAgyStatusLine(payload(0.65, 14398), ""); err != nil {
		releaseCache()
		t.Fatalf("debounced ingest failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= agyHookLockWait {
		releaseCache()
		t.Fatalf("debounced ingest waited on cache lock (%v)", elapsed)
	}
	if got := c.readCache()[key].FetchedAt; got != firstFetchedAt {
		releaseCache()
		t.Fatalf("debounced ingest rewrote cache: fetchedAt %d != %d", got, firstFetchedAt)
	}

	// When quota actually changes while cache.lock is held, fail fast within agyHookLockWait
	// instead of blocking for the 15s lockWait and getting SIGKILLed by agy.
	start = time.Now()
	if _, err := c.IngestAgyStatusLine(payload(0.50, 14397), ""); err != nil {
		releaseCache()
		t.Fatalf("contended cache ingest returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		releaseCache()
		t.Fatalf("contended cache ingest blocked too long: %v", elapsed)
	}
	releaseCache()

	// Once unlocked, the changed quota writes immediately even within the 15s window.
	if _, err := c.IngestAgyStatusLine(payload(0.50, 14396), ""); err != nil {
		t.Fatalf("changed quota ingest failed: %v", err)
	}
	if got := c.readCache()[key].FetchedAt; got != now.Add(2*time.Second).UnixMilli() {
		t.Fatalf("changed quota did not update cache: fetchedAt=%d", got)
	}

	// Contended accounts.lock on a new account also fails fast without error.
	releaseIdx := holdTestLock(t, c.indexLockFile())
	start = time.Now()
	if _, err := c.IngestAgyStatusLine([]byte(`{"email":"other@example.com","plan_tier":"Pro"}`), ""); err != nil {
		releaseIdx()
		t.Fatalf("contended index ingest returned error: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		releaseIdx()
		t.Fatalf("contended index ingest blocked too long: %v", elapsed)
	}
	releaseIdx()
}

func jsonNumber(v float64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// agyProbeSandbox isolates statusLine probes from the developer's machine:
// HOME and PATH point at a temp dir, agyProbeExtraPathDirs is cleared, and with
// withAiu an `aiu` on PATH re-executes this test binary as a real `aiu hook agy`.
func agyProbeSandbox(t *testing.T, withAiu bool) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	restoreDirs := agyProbeExtraPathDirs
	agyProbeExtraPathDirs = nil
	t.Cleanup(func() { agyProbeExtraPathDirs = restoreDirs })
	timeout := agyProbeTimeout
	t.Cleanup(func() { agyProbeTimeout = timeout })
	agyProbeTimeout = 15 * time.Second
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
		writeExecutable(t, filepath.Join(bin, "aiu"), "#!/bin/sh\nAIU_CORE_FAKE_AIU=1 exec '"+exe+"' \"$@\"\n")
	}
	return home
}

func writeExecutable(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func workingPython(t *testing.T) string {
	t.Helper()
	for _, dir := range []string{"/usr/bin", "/usr/local/bin", "/opt/homebrew/bin"} {
		path := filepath.Join(dir, "python3")
		if out, err := exec.Command(path, "-c", "print(1)").Output(); err == nil && strings.TrimSpace(string(out)) == "1" {
			return path
		}
	}
	return ""
}

func writeAgyStatusLine(t *testing.T, c *Config, command string, enabled *bool) string {
	t.Helper()
	sl := map[string]any{"type": "command", "command": command}
	if enabled != nil {
		sl["enabled"] = *enabled
	}
	raw, err := json.MarshalIndent(map[string]any{"colorScheme": "tokyo night", "statusLine": sl}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(c.AgySettingsFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(c.AgySettingsFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func assertAgySettingsUnchanged(t *testing.T, c *Config, want string) {
	t.Helper()
	got, err := os.ReadFile(c.AgySettingsFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("custom settings.json was modified:\n%s", got)
	}
}

func assertNoProbeLeftovers(t *testing.T, c *Config) {
	t.Helper()
	leftovers, _ := filepath.Glob(filepath.Join(c.Dir, "agy-probe-*"))
	if len(leftovers) != 0 {
		t.Fatalf("probe acknowledgements left behind: %v", leftovers)
	}
}

// The forwarding statusline script from the bug report, verbatim.
const agyForwardingScript = `#!/usr/bin/env bash
input=$(cat)
for _aiu in "$HOME/.local/bin/aiu" "$(command -v aiu 2>/dev/null)"; do
  if [ -n "$_aiu" ] && [ -x "$_aiu" ]; then
    (printf '%s' "$input" | "$_aiu" hook agy >/dev/null 2>&1) </dev/null >/dev/null 2>&1 &
    break
  fi
done
echo "custom statusline"
`

func TestSetupAgyStatusLineAdoptsProvenCustomForwarders(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	python := workingPython(t)
	cases := []struct {
		name    string
		command string
		files   map[string]string // relative to HOME
		python  bool
	}{
		{
			name:    "script forwarding in the background",
			command: "~/.gemini/antigravity-cli/statusline.sh",
			files:   map[string]string{".gemini/antigravity-cli/statusline.sh": agyForwardingScript},
		},
		{
			name:    "inline tee process substitution",
			command: "tee >(aiu hook agy) | ~/.gemini/antigravity-cli/custom.sh",
			files:   map[string]string{".gemini/antigravity-cli/custom.sh": "#!/bin/sh\ncat >/dev/null\necho custom\n"},
		},
		{
			name:    "aiu's own suggested wrapper snippet",
			command: AgyHookSnippet("aiu", "~/.gemini/antigravity-cli/custom.sh"),
			files:   map[string]string{".gemini/antigravity-cli/custom.sh": "#!/bin/sh\ncat >/dev/null\necho custom\n"},
		},
		{
			name:    "hook reached well after the renderer exits",
			command: "input=$(cat); (sleep 1; printf '%s' \"$input\" | aiu hook agy) >/dev/null 2>&1 & echo custom",
		},
		{
			name:    "if condition invoking hook",
			command: "if aiu hook agy; then echo custom; fi",
		},
		{
			name:    "eval runtime-assembled hook",
			command: `eval "$(printf '%s %s %s' aiu hook agy)"`,
		},
		{
			name:    "multiline python subprocess",
			command: "PYTHON ~/forward.py",
			files: map[string]string{
				"forward.py": "import subprocess, sys\nsubprocess.run([\"aiu\",\n\"hook\",\n\"agy\"], stdin=sys.stdin)\nprint(\"custom\")\n",
			},
			python: true,
		},
		{
			name:    "script checking AIU_AGY_PROBE and realistic quota field",
			command: "~/probe-aware.sh",
			files: map[string]string{
				"probe-aware.sh": "#!/bin/sh\n[ \"$AIU_AGY_PROBE\" = \"1\" ] || exit 1\ninput=$(cat)\ncase \"$input\" in *'\"product\":\"antigravity\"'*) printf '%s' \"$input\" | aiu hook agy ;; esac\n",
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := agyProbeSandbox(t, true)
			command := tc.command
			if tc.python {
				if python == "" {
					t.Skip("no working python3")
				}
				command = strings.Replace(command, "PYTHON", python, 1)
			}
			for rel, body := range tc.files {
				writeExecutable(t, filepath.Join(home, rel), body)
			}
			c := newAgyTestConfig(t, now)
			if err := withFileLock(c.indexLockFile(), func() error {
				idx, err := c.LoadIndex()
				if err != nil {
					return err
				}
				addIgnoredAgy(idx, "removed@gmail.com")
				return c.saveIndex(idx)
			}); err != nil {
				t.Fatal(err)
			}
			settings := writeAgyStatusLine(t, c, command, nil)

			st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
			if err != nil {
				t.Fatalf("SetupAgyStatusLine: %v", err)
			}
			if !st.CustomExisting || !st.Configured || !st.AlreadyConfigured || st.ExistingCommand != command {
				t.Fatalf("expected proven custom forwarder, got %+v", st)
			}
			assertAgySettingsUnchanged(t, c, settings)
			assertNoProbeLeftovers(t, c)
			idx, err := c.LoadIndex()
			if err != nil {
				t.Fatal(err)
			}
			if len(idx.IgnoredAgy) != 0 {
				t.Fatalf("re-opt-in must clear IgnoredAgy, got %v", idx.IgnoredAgy)
			}
			if len(idx.Accounts) != 0 || c.AgyActiveEmail() != "" {
				t.Fatalf("probe payload must not be ingested: accounts=%v active=%q", idx.Accounts, c.AgyActiveEmail())
			}
			if hs := c.AgyHookConfigured(); !hs.Configured || !hs.CustomExisting || hs.Command != command {
				t.Fatalf("AgyHookConfigured should report the proven forwarder, got %+v", hs)
			}
		})
	}
}

// Every input that defeated the earlier static parser, plus forwarding into a
// different AIU state dir or missing binary: none gets a real `aiu hook agy` to
// acknowledge the probe, so none is accepted, however it is spelled.
func TestSetupAgyStatusLineRejectsCustomCommandsThatDoNotForward(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	python := workingPython(t)
	cases := []struct {
		name    string
		command string
		files   map[string]string
		python  bool
	}{
		{name: "echoed text", command: "cat >/dev/null; echo 'aiu hook agy'"},
		{name: "comment in bash -c", command: "bash -c 'cat >/dev/null # aiu hook agy'"},
		{name: "heredoc", command: "~/heredoc.sh", files: map[string]string{"heredoc.sh": "#!/bin/sh\ncat >/dev/null\ncat <<'EOF'\naiu hook agy\nEOF\n"}},
		{name: "printed argv list", command: "printf '%s\\n' '[\"aiu\", \"hook\", \"agy\"]'"},
		{name: "real python print list", command: "PYTHON ~/print.py", files: map[string]string{"print.py": "import sys\nsys.stdin.read()\nprint([\"aiu\", \"hook\", \"agy\"])\n"}, python: true},
		{name: "dead branch", command: "cat >/dev/null; false && aiu hook agy; echo custom"},
		{name: "hook starved of stdin", command: "aiu hook agy </dev/null; cat >/dev/null"},
		{name: "other state dir", command: "AIU_CONFIG_DIR=\"$HOME/elsewhere\" aiu hook agy"},
		{name: "missing aiu binary path", command: "~/broken.sh", files: map[string]string{"broken.sh": "#!/bin/sh\ninput=$(cat)\nprintf '%s' \"$input\" | \"$HOME/missing/aiu\" hook agy >/dev/null 2>&1\necho custom\n"}},
		{name: "missing script", command: "~/.gemini/antigravity-cli/missing.sh"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := agyProbeSandbox(t, true)
			command := tc.command
			if tc.python {
				if python == "" {
					t.Skip("no working python3")
				}
				command = strings.Replace(command, "PYTHON", python, 1)
			}
			for rel, body := range tc.files {
				writeExecutable(t, filepath.Join(home, rel), body)
			}
			c := newAgyTestConfig(t, now)
			settings := writeAgyStatusLine(t, c, command, nil)
			st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
			if err != nil {
				t.Fatalf("SetupAgyStatusLine: %v", err)
			}
			if !st.CustomExisting || st.Configured || st.AlreadyConfigured || st.ExistingCommand != command {
				t.Fatalf("expected unproven custom command conflict, got %+v", st)
			}
			assertAgySettingsUnchanged(t, c, settings)
			assertNoProbeLeftovers(t, c)
			if hs := c.AgyHookConfigured(); hs.Configured || !hs.CustomExisting {
				t.Fatalf("AgyHookConfigured must not report an unproven command, got %+v", hs)
			}
		})
	}
}

func TestAgyCustomForwarderAttestationBoundaries(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	home := agyProbeSandbox(t, true)
	runs := filepath.Join(home, "runs")
	script := filepath.Join(home, ".gemini", "antigravity-cli", "statusline.sh")
	writeExecutable(t, script, "#!/bin/sh\necho run >> \"$HOME/runs\"\n"+strings.TrimPrefix(agyForwardingScript, "#!/usr/bin/env bash\n"))
	countRuns := func() int {
		data, _ := os.ReadFile(runs)
		return strings.Count(string(data), "run\n")
	}
	c := newAgyTestConfig(t, now)
	if err := withFileLock(c.indexLockFile(), func() error {
		return c.saveIndex(&Index{Version: 1, IgnoredAgy: []string{"removed@gmail.com"}})
	}); err != nil {
		t.Fatal(err)
	}
	command := "~/.gemini/antigravity-cli/statusline.sh"

	// Disabled: reported unconfigured, left untouched, never run, and does NOT clear IgnoredAgy.
	off := false
	settings := writeAgyStatusLine(t, c, command, &off)
	st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil {
		t.Fatal(err)
	}
	if !st.CustomExisting || !st.Disabled || st.Configured {
		t.Fatalf("disabled custom hook: got %+v", st)
	}
	assertAgySettingsUnchanged(t, c, settings)
	if hs := c.AgyHookConfigured(); hs.Configured || !hs.Disabled {
		t.Fatalf("disabled custom hook must report Configured=false, got %+v", hs)
	}
	if n := countRuns(); n != 0 {
		t.Fatalf("a disabled statusLine command must never be run, ran %d times", n)
	}
	if idx, err := c.LoadIndex(); err != nil || len(idx.IgnoredAgy) != 1 {
		t.Fatalf("disabled custom hook must not clear IgnoredAgy: idx=%+v err=%v", idx, err)
	}

	// Enabled: proven once by setup.
	settings = writeAgyStatusLine(t, c, command, nil)
	if st, err := c.SetupAgyStatusLine("~/.local/bin/aiu"); err != nil || !st.Configured {
		t.Fatalf("enabled forwarder: got %+v, %v", st, err)
	}
	assertAgySettingsUnchanged(t, c, settings)
	if n := countRuns(); n != 1 {
		t.Fatalf("setup should run the command exactly once, ran %d times", n)
	}

	// Read-only checks never execute the command.
	for range 3 {
		if !c.AgyHookConfigured().Configured {
			t.Fatal("proven forwarder should stay configured")
		}
	}
	if n := countRuns(); n != 1 {
		t.Fatalf("AgyHookConfigured executed the statusLine command (%d runs)", n)
	}

	// Disabling a proven command turns it off without touching the attestation.
	writeAgyStatusLine(t, c, command, &off)
	if hs := c.AgyHookConfigured(); hs.Configured || !hs.Disabled {
		t.Fatalf("disabled proven forwarder must report Configured=false, got %+v", hs)
	}

	// The attestation binds the exact command string.
	writeAgyStatusLine(t, c, command+" --theme dark", nil)
	if hs := c.AgyHookConfigured(); hs.Configured || !hs.CustomExisting {
		t.Fatalf("a changed command must not inherit the attestation, got %+v", hs)
	}
	if n := countRuns(); n != 1 {
		t.Fatalf("read-only checks executed the command (%d runs)", n)
	}

	// Re-running setup re-proves: a script that stopped forwarding loses it.
	writeAgyStatusLine(t, c, command, nil)
	writeExecutable(t, script, "#!/bin/sh\ncat >/dev/null\necho custom\n")
	st, err = c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || st.Configured || !st.CustomExisting {
		t.Fatalf("stale forwarder: got %+v, %v", st, err)
	}
	if hs := c.AgyHookConfigured(); hs.Configured {
		t.Fatalf("failed re-proof must withdraw the attestation, got %+v", hs)
	}
}

func TestSetupAgyStatusLineBoundsHungCustomCommand(t *testing.T) {
	agyProbeSandbox(t, true)
	agyProbeTimeout = 300 * time.Millisecond
	c := newAgyTestConfig(t, time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC))
	settings := writeAgyStatusLine(t, c, "sleep 30 & cat >/dev/null; sleep 30", nil)
	start := time.Now()
	st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || st.Configured || !st.CustomExisting {
		t.Fatalf("hung command: got %+v, %v", st, err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("probe was not bounded: took %s", elapsed)
	}
	assertAgySettingsUnchanged(t, c, settings)
	assertNoProbeLeftovers(t, c)
}

func TestIngestAgyStatusLineProbePayload(t *testing.T) {
	c := newAgyTestConfig(t, time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC))
	nonce := strings.Repeat("ab", 16)
	if saved, err := c.IngestAgyStatusLine([]byte(`{"aiu_probe":"`+nonce+`","email":"user@gmail.com"}`), ""); err != nil || saved != nil {
		t.Fatalf("probe payload: saved=%v err=%v", saved, err)
	}
	if _, err := os.Stat(c.agyProbeAckFile(nonce)); err != nil {
		t.Fatalf("probe was not acknowledged: %v", err)
	}
	if idx, _ := c.LoadIndex(); len(idx.Accounts) != 0 || c.AgyActiveEmail() != "" {
		t.Fatalf("probe payload must not be ingested: %+v", idx.Accounts)
	}
	for _, bad := range []string{"../../escape", strings.Repeat("AB", 16), "abc"} {
		if saved, err := c.IngestAgyStatusLine([]byte(`{"aiu_probe":"`+bad+`"}`), ""); err != nil || saved != nil {
			t.Fatalf("malformed nonce %q: saved=%v err=%v", bad, saved, err)
		}
	}
	entries, _ := filepath.Glob(filepath.Join(c.Dir, "*"))
	if len(entries) != 1 {
		t.Fatalf("malformed nonces must write nothing, found %v", entries)
	}
}

func TestAgyProbeReachesUserBinDirsMissingFromPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix user bin fallback PATH dirs and POSIX shell fixture")
	}
	home := agyProbeSandbox(t, false)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	aiu := filepath.Join(home, ".local", "bin", "aiu")
	writeExecutable(t, aiu, "#!/bin/sh\nAIU_CORE_FAKE_AIU=1 exec '"+exe+"' \"$@\"\n")

	c := newAgyTestConfig(t, time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC))
	if ok, err := c.probeAgyForwarding(context.Background(), "aiu hook agy"); err != nil || ok {
		t.Fatalf("aiu should be unreachable without ~/.local/bin in PATH or extra dirs: ok=%v err=%v", ok, err)
	}
	agyProbeExtraPathDirs = []string{"~/.local/bin"}
	if ok, err := c.probeAgyForwarding(context.Background(), "aiu hook agy"); err != nil || !ok {
		t.Fatalf("probe did not reach aiu in ~/.local/bin via agyProbeExtraPathDirs: ok=%v err=%v", ok, err)
	}
	if got, want := agyProbePath(filepath.Join(home, ".local", "bin")+":/bin"), filepath.Join(home, ".local", "bin")+":/bin:"+filepath.Dir(exe); got != want {
		t.Fatalf("agyProbePath = %q, want %q", got, want)
	}
}

func TestRecordAgyForwardingHonorsContextCancelWhileLockHeld(t *testing.T) {
	c := newAgyTestConfig(t, time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC))
	if err := c.saveIndex(&Index{Version: 1, IgnoredAgy: []string{"ignored@example.com"}}); err != nil {
		t.Fatal(err)
	}
	release := holdTestLock(t, c.indexLockFile())
	defer release()

	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(100*time.Millisecond, cancel)
	defer timer.Stop()

	start := time.Now()
	err := c.recordAgyForwarding(ctx, "custom.sh", true)
	elapsed := time.Since(start)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled while lock held, got %v", err)
	}
	if elapsed >= time.Second {
		t.Fatalf("recordAgyForwarding waited too long after cancel: %s", elapsed)
	}
	release()

	idx, err := c.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if idx.AgyForwarder != nil {
		t.Fatalf("cancelled recordAgyForwarding must not write AgyForwarder: %+v", idx.AgyForwarder)
	}
	if len(idx.IgnoredAgy) != 1 || idx.IgnoredAgy[0] != "ignored@example.com" {
		t.Fatalf("cancelled recordAgyForwarding must preserve IgnoredAgy: %+v", idx.IgnoredAgy)
	}
}
