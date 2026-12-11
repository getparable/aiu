package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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

	// Custom wrapper/pipeline that includes `aiu hook agy` must be preserved and recognized as configured.
	wrapped := "{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"tee >(aiu hook agy) | ~/.gemini/antigravity-cli/custom.sh\"\n  }\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(wrapped), 0o600); err != nil {
		t.Fatal(err)
	}
	st4, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || !st4.CustomExisting || !st4.Configured || !st4.AlreadyConfigured {
		t.Fatalf("expected wrapped command recognized as configured CustomExisting, got %+v, %v", st4, err)
	}
	if cfgSt := c.AgyHookConfigured(); !cfgSt.Configured || !cfgSt.CustomExisting {
		t.Fatalf("expected AgyHookConfigured to recognize wrapped command, got %+v", cfgSt)
	}
	afterWrapped, _ := os.ReadFile(c.AgySettingsFile)
	if string(afterWrapped) != wrapped {
		t.Fatalf("wrapped custom statusLine was modified:\n%s", string(afterWrapped))
	}
}

func TestSetupAgyStatusLineCustomForwardingScript(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)

	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	scriptDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(c.AgySettingsFile), 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Custom script that forwards stdin to `aiu hook agy` via a shell variable.
	forwardingScript := filepath.Join(scriptDir, "statusline.sh")
	scriptBody := `#!/usr/bin/env bash
input=$(cat)
for _aiu in "$HOME/.local/bin/aiu" "$(command -v aiu 2>/dev/null)"; do
  if [ -n "$_aiu" ] && [ -x "$_aiu" ]; then
    (printf '%s' "$input" | "$_aiu" hook agy >/dev/null 2>&1) </dev/null >/dev/null 2>&1 &
    break
  fi
done
echo "custom statusline"
`
	if err := os.WriteFile(forwardingScript, []byte(scriptBody), 0o755); err != nil {
		t.Fatal(err)
	}
	settingsJSON := "{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"~/.gemini/antigravity-cli/statusline.sh\"\n  }\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(settingsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	// Also verify re-opt-in clears IgnoredAgy for custom forwarding scripts.
	if _, err := c.IngestAgyStatusLine([]byte(`{"product":"antigravity","email":"user@gmail.com","plan_tier":"Ultra"}`), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := c.RemoveAccount("agy:user@gmail.com", Antigravity); err != nil {
		t.Fatal(err)
	}
	if saved, err := c.IngestAgyStatusLine([]byte(`{"product":"antigravity","email":"user@gmail.com","plan_tier":"Ultra"}`), ""); err != nil || saved != nil {
		t.Fatalf("expected removed account to stay ignored, got saved=%+v err=%v", saved, err)
	}

	st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || !st.Configured || !st.AlreadyConfigured || !st.CustomExisting {
		t.Fatalf("expected forwarding script recognized as configured CustomExisting, got %+v, %v", st, err)
	}
	if cfgSt := c.AgyHookConfigured(); !cfgSt.Configured || !cfgSt.CustomExisting {
		t.Fatalf("expected AgyHookConfigured to recognize forwarding script, got %+v", cfgSt)
	}
	after, _ := os.ReadFile(c.AgySettingsFile)
	if string(after) != settingsJSON {
		t.Fatalf("settings.json was modified for forwarding script:\n%s", string(after))
	}
	if saved, err := c.IngestAgyStatusLine([]byte(`{"product":"antigravity","email":"user@gmail.com","plan_tier":"Ultra"}`), ""); err != nil || saved == nil {
		t.Fatalf("expected forwarding script SetupAgyStatusLine to clear ignored list, got saved=%+v err=%v", saved, err)
	}

	// 2. Interpreter-invoked forwarding script (e.g. `bash -e ~/.gemini/antigravity-cli/statusline.sh`).
	bashSettings := "{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"/usr/bin/env bash -e ~/.gemini/antigravity-cli/statusline.sh\"\n  }\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(bashSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	if cfgSt := c.AgyHookConfigured(); !cfgSt.Configured || !cfgSt.CustomExisting {
		t.Fatalf("expected interpreter-invoked forwarding script recognized, got %+v", cfgSt)
	}

	// 3. Disabled custom forwarding script must remain unconfigured and untouched.
	disabledSettings := "{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"~/.gemini/antigravity-cli/statusline.sh\",\n    \"enabled\": false\n  }\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(disabledSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	stDisabled, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || stDisabled.Configured || !stDisabled.CustomExisting {
		t.Fatalf("expected disabled forwarding script reported as unconfigured CustomExisting, got %+v, %v", stDisabled, err)
	}
	if cfgSt := c.AgyHookConfigured(); cfgSt.Configured || !cfgSt.CustomExisting {
		t.Fatalf("expected disabled forwarding script not configured, got %+v", cfgSt)
	}

	// 4. Script with only a commented-out `aiu hook agy` must NOT be treated as configured.
	commentedScript := filepath.Join(scriptDir, "commented.sh")
	commentedBody := "#!/usr/bin/env bash\n# printf '%s' \"$input\" | aiu hook agy\necho ok # aiu hook agy\n"
	if err := os.WriteFile(commentedScript, []byte(commentedBody), 0o755); err != nil {
		t.Fatal(err)
	}
	commentedSettings := "{\n  \"statusLine\": {\n    \"type\": \"command\",\n    \"command\": \"~/.gemini/antigravity-cli/commented.sh\"\n  }\n}\n"
	if err := os.WriteFile(c.AgySettingsFile, []byte(commentedSettings), 0o600); err != nil {
		t.Fatal(err)
	}
	stCommented, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
	if err != nil || stCommented.Configured || !stCommented.CustomExisting {
		t.Fatalf("expected commented-out hook script treated as unconfigured CustomExisting, got %+v, %v", stCommented, err)
	}
	if cfgSt := c.AgyHookConfigured(); cfgSt.Configured || !cfgSt.CustomExisting {
		t.Fatalf("expected commented-out hook script not configured, got %+v", cfgSt)
	}
}

func TestSetupAgyStatusLineInvocationDetection(t *testing.T) {
	now := time.Date(2026, 11, 22, 14, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)

	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	scriptDir := filepath.Join(fakeHome, ".gemini", "antigravity-cli")
	if err := os.MkdirAll(scriptDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(c.AgySettingsFile), 0o755); err != nil {
		t.Fatal(err)
	}

	writeSettingsCmd := func(cmd string) {
		t.Helper()
		b, err := json.Marshal(map[string]any{
			"statusLine": map[string]any{
				"type":    "command",
				"command": cmd,
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(c.AgySettingsFile, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	inlineCases := []struct {
		name           string
		cmd            string
		wantConfigured bool
	}{
		{
			name:           "echo single-quoted hook text",
			cmd:            `echo 'aiu hook agy'`,
			wantConfigured: false,
		},
		{
			name:           "inline bash comment mentioning hook",
			cmd:            `bash -c 'my-renderer # aiu hook agy'`,
			wantConfigured: false,
		},
		{
			name:           "inline sh -lc echoing quoted hook text",
			cmd:            `sh -lc "echo 'aiu hook agy'"`,
			wantConfigured: false,
		},
		{
			name:           "inline bash -c actually invoking hook",
			cmd:            `bash -c 'input=$(cat); printf "%s" "$input" | aiu hook agy >/dev/null 2>&1 || true; my-renderer'`,
			wantConfigured: true,
		},
		{
			name:           "inline bash -lc with process substitution",
			cmd:            `bash -lc 'tee >(aiu hook agy) | my-renderer'`,
			wantConfigured: true,
		},
		{
			name:           "inline bash -c with if condition",
			cmd:            `bash -c 'if aiu hook agy; then echo rendered; fi'`,
			wantConfigured: true,
		},
		{
			name:           "inline pwsh -Command with double-quoted Windows path",
			cmd:            `pwsh -Command '& "C:\Users\Alice\aiu.exe" hook agy; my-renderer'`,
			wantConfigured: true,
		},
	}

	for _, tc := range inlineCases {
		t.Run(tc.name, func(t *testing.T) {
			writeSettingsCmd(tc.cmd)
			st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
			if err != nil {
				t.Fatalf("SetupAgyStatusLine(%q) error = %v", tc.cmd, err)
			}
			if !st.CustomExisting || st.Configured != tc.wantConfigured {
				t.Fatalf("SetupAgyStatusLine(%q) = %+v, want CustomExisting=true Configured=%v", tc.cmd, st, tc.wantConfigured)
			}
			cfgSt := c.AgyHookConfigured()
			if !cfgSt.CustomExisting || cfgSt.Configured != tc.wantConfigured {
				t.Fatalf("AgyHookConfigured(%q) = %+v, want CustomExisting=true Configured=%v", tc.cmd, cfgSt, tc.wantConfigured)
			}
		})
	}

	scriptCases := []struct {
		name           string
		filename       string
		body           string
		wantConfigured bool
	}{
		{
			name:     "shell script echoing quoted var and literal",
			filename: "echo-only.sh",
			body: `#!/usr/bin/env bash
echo "aiu hook agy"
AIU="$HOME/.local/bin/aiu"
echo "$AIU hook agy"
`,
			wantConfigured: false,
		},
		{
			name:     "python script calling subprocess array",
			filename: "hook.py",
			body: `#!/usr/bin/env python3
import subprocess, sys
data = sys.stdin.read()
subprocess.run(["aiu", "hook", "agy"], input=data, text=True)
print("ok")
`,
			wantConfigured: true,
		},
		{
			name:     "python script calling multiline subprocess array",
			filename: "hook-multiline.py",
			body: `#!/usr/bin/env python3
import subprocess, sys
data = sys.stdin.read()
subprocess.run([
    "aiu",
    "hook", # forward to aiu
    "agy",
], input=data, text=True)
print("ok")
`,
			wantConfigured: true,
		},
		{
			name:     "python script with commented-out multiline subprocess array",
			filename: "hook-multiline-commented.py",
			body: `#!/usr/bin/env python3
# subprocess.run([
#     "aiu",
#     "hook",
#     "agy",
# ])
args = [
    "aiu",
    # "hook",
    "agy",
]
print("ok")
`,
			wantConfigured: false,
		},
		{
			name:     "python script only printing text",
			filename: "print-only.py",
			body: `#!/usr/bin/env python3
print("aiu hook agy")
`,
			wantConfigured: false,
		},
		{
			name:     "powershell script with double-quoted Windows executable path",
			filename: "ps-hook.ps1",
			body:     "& \"C:\\Users\\Alice\\aiu.exe\" hook agy\n",
			wantConfigured: true,
		},
		{
			name:     "shell script invoking hook as if condition",
			filename: "if-hook.sh",
			body:     "#!/usr/bin/env bash\nif aiu hook agy; then echo rendered; fi\n",
			wantConfigured: true,
		},
	}

	for _, tc := range scriptCases {
		t.Run(tc.name, func(t *testing.T) {
			scriptPath := filepath.Join(scriptDir, tc.filename)
			if err := os.WriteFile(scriptPath, []byte(tc.body), 0o755); err != nil {
				t.Fatal(err)
			}
			writeSettingsCmd(scriptPath)
			st, err := c.SetupAgyStatusLine("~/.local/bin/aiu")
			if err != nil {
				t.Fatalf("SetupAgyStatusLine(%s) error = %v", tc.filename, err)
			}
			if !st.CustomExisting || st.Configured != tc.wantConfigured {
				t.Fatalf("SetupAgyStatusLine(%s) = %+v, want CustomExisting=true Configured=%v", tc.filename, st, tc.wantConfigured)
			}
			cfgSt := c.AgyHookConfigured()
			if !cfgSt.CustomExisting || cfgSt.Configured != tc.wantConfigured {
				t.Fatalf("AgyHookConfigured(%s) = %+v, want CustomExisting=true Configured=%v", tc.filename, cfgSt, tc.wantConfigured)
			}
		})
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
