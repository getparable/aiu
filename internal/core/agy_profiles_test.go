package core

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func agyUsageSampleJSON(gem5h, gemWk, p35h, p3Wk float64, reset5h, resetWk time.Time) []byte {
	return []byte(fmt.Sprintf(`{
  "status": "SUCCESS",
  "command": {
    "name": "usage",
    "data": {
      "groups": [
        {
          "name": "Gemini Models",
          "buckets": [
            {"id": "gemini-weekly", "window": "weekly", "remaining_fraction": %v, "reset_time": %q},
            {"id": "gemini-5h", "window": "5h", "remaining_fraction": %v, "reset_time": %q}
          ]
        },
        {
          "name": "Claude and GPT models",
          "buckets": [
            {"id": "3p-weekly", "window": "weekly", "remaining_fraction": %v, "reset_time": %q},
            {"id": "3p-5h", "window": "5h", "remaining_fraction": %v}
          ]
        }
      ]
    }
  }
}`, gemWk, resetWk.UTC().Format(time.RFC3339), gem5h, reset5h.UTC().Format(time.RFC3339), p3Wk, resetWk.UTC().Format(time.RFC3339), p35h))
}

func TestLoginAgyProfileAndCollect(t *testing.T) {
	now := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)
	c.Now = func() time.Time { return now }

	var mu sync.Mutex
	nextLoginEmail := "acct1@gmail.com"
	var usageCalls []string
	var loginFlags [][]string
	usageByProfile := map[string][]byte{}

	c.RunAgy = func(_ context.Context, profileDir string, args []string, _ AgyExecIO) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case len(args) >= 1 && args[0] == "login" && !slices.Contains(args, "--status"):
			loginFlags = append(loginFlags, slices.Clone(args))
			if err := os.MkdirAll(filepath.Join(profileDir, ".gemini"), 0o700); err != nil {
				return nil, err
			}
			if err := os.WriteFile(filepath.Join(profileDir, ".gemini", "email.txt"), []byte(nextLoginEmail), 0o600); err != nil {
				return nil, err
			}
			return nil, nil
		case len(args) == 2 && args[0] == "login" && args[1] == "--status":
			b, err := os.ReadFile(filepath.Join(profileDir, ".gemini", "email.txt"))
			if err != nil {
				return nil, errors.New("Error: not signed in; run 'agy login' to sign in")
			}
			return []byte("Signed in as " + strings.TrimSpace(string(b)) + " (Google OAuth).\n"), nil
		case len(args) == 2 && args[0] == "usage" && args[1] == "--json":
			b, err := os.ReadFile(filepath.Join(profileDir, ".gemini", "email.txt"))
			if err != nil {
				return nil, errors.New("Error: Please sign in to view account usage.")
			}
			email := strings.TrimSpace(string(b))
			usageCalls = append(usageCalls, email)
			if raw, ok := usageByProfile[email]; ok {
				return raw, nil
			}
			return agyUsageSampleJSON(0.9, 0.5, 1.0, 0.7, now.Add(3*time.Hour), now.Add(6*24*time.Hour)), nil
		default:
			return nil, fmt.Errorf("unexpected agy args: %v", args)
		}
	}

	// 1. Add first account via browser login.
	saved1, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{Label: "work"})
	if err != nil {
		t.Fatalf("LoginAgyProfile(acct1) failed: %v", err)
	}
	if !saved1.IsNew || saved1.Record.Email != "acct1@gmail.com" || saved1.Record.Label != "work" || saved1.Record.AgyProfile == "" {
		t.Fatalf("unexpected saved1: %+v", saved1)
	}

	// 2. Add second account via --no-browser.
	nextLoginEmail = "acct2@gmail.com"
	usageByProfile["acct2@gmail.com"] = agyUsageSampleJSON(0.6, 0.4, 0.8, 0.3, now.Add(2*time.Minute), now.Add(5*24*time.Hour))
	saved2, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{NoBrowser: true})
	if err != nil {
		t.Fatalf("LoginAgyProfile(acct2) failed: %v", err)
	}
	if !saved2.IsNew || saved2.Record.Email != "acct2@gmail.com" || saved2.Record.AgyProfile == "" || saved2.Record.AgyProfile == saved1.Record.AgyProfile {
		t.Fatalf("unexpected saved2: %+v", saved2)
	}
	if len(loginFlags) != 2 || slices.Contains(loginFlags[0], "--no-browser") || !slices.Contains(loginFlags[1], "--no-browser") {
		t.Fatalf("unexpected login flags: %+v", loginFlags)
	}

	// Both profile dirs must exist on disk.
	dir1, _ := c.agyProfileDir(saved1.Record.AgyProfile)
	dir2, _ := c.agyProfileDir(saved2.Record.AgyProfile)
	for _, d := range []string{dir1, dir2} {
		if info, err := os.Stat(d); err != nil || !info.IsDir() {
			t.Fatalf("expected profile dir %s to exist, err=%v", d, err)
		}
	}

	// 3. Collect immediately reuses cached readings (zero additional agy usage calls).
	usageCalls = nil
	snap, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(snap.Results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(snap.Results))
	}
	if len(usageCalls) != 0 {
		t.Fatalf("expected fresh cache hit with 0 polls, got %v", usageCalls)
	}
	w1 := NormalizeWindows(snap.Results[0].Usage, now)
	if len(w1) != 4 || w1[0].Percent != 10 {
		t.Fatalf("unexpected acct1 windows: %+v", w1)
	}

	// 4. Window rollover on acct2 (at +3m, still inside MinFetchSpacing) triggers re-poll ONLY for acct2.
	now = now.Add(3 * time.Minute)
	usageByProfile["acct2@gmail.com"] = agyUsageSampleJSON(1.0, 0.4, 0.8, 0.3, now.Add(5*time.Hour), now.Add(5*24*time.Hour))
	snap, err = c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect after rollover failed: %v", err)
	}
	if !slices.Equal(usageCalls, []string{"acct2@gmail.com"}) {
		t.Fatalf("expected rollover re-poll only for acct2, got %v", usageCalls)
	}

	// 5. After MinFetchSpacing, both accounts poll; statusLine reading for acct1 prevents redundant poll and enriches PlanType.
	now = now.Add(MinFetchSpacing + time.Second)
	usageCalls = nil
	if _, err := c.IngestAgyStatusLine([]byte(`{"product":"antigravity","email":"acct1@gmail.com","plan_tier":"Ultra","quota":{"gemini-5h":{"remaining_fraction":0.75,"reset_time":"`+now.Add(2*time.Hour).Format(time.RFC3339)+`"}}}`), ""); err != nil {
		t.Fatalf("IngestAgyStatusLine failed: %v", err)
	}
	snap, err = c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect after statusLine failed: %v", err)
	}
	if !slices.Equal(usageCalls, []string{"acct2@gmail.com"}) {
		t.Fatalf("expected only acct2 polled when acct1 had fresh statusLine reading, got %v", usageCalls)
	}
	if snap.Results[0].Record.AgyProfile != saved1.Record.AgyProfile || snap.Results[0].Record.PlanType != "Ultra" {
		t.Fatalf("expected acct1 to keep AgyProfile and gain PlanType, got %+v", snap.Results[0].Record)
	}

	// 6. Removing acct1 deletes its isolated profile directory; logging back in clears IgnoredAgy.
	if _, err := c.RemoveAccount("agy:work", Antigravity); err != nil {
		t.Fatalf("RemoveAccount failed: %v", err)
	}
	if _, err := os.Stat(dir1); !os.IsNotExist(err) {
		t.Fatalf("expected profile dir %s to be deleted on remove, err=%v", dir1, err)
	}
	nextLoginEmail = "acct1@gmail.com"
	readded, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{Label: "work"})
	if err != nil {
		t.Fatalf("re-login after remove failed: %v", err)
	}
	if !readded.IsNew {
		t.Fatalf("expected re-added account to be new")
	}
	idx, err := c.LoadIndex()
	if err != nil {
		t.Fatal(err)
	}
	if isIgnoredAgy(idx, "acct1@gmail.com") {
		t.Fatalf("expected acct1@gmail.com removed from IgnoredAgy after LoginAgyProfile")
	}
}

func TestLoginAgyProfileRelinkMismatch(t *testing.T) {
	now := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)

	loginEmail := "orig@gmail.com"
	c.RunAgy = func(_ context.Context, profileDir string, args []string, _ AgyExecIO) ([]byte, error) {
		switch {
		case len(args) >= 1 && args[0] == "login" && !slices.Contains(args, "--status"):
			if err := os.MkdirAll(filepath.Join(profileDir, ".gemini"), 0o700); err != nil {
				return nil, err
			}
			return nil, os.WriteFile(filepath.Join(profileDir, ".gemini", "marker.txt"), []byte(loginEmail), 0o600)
		case len(args) == 2 && args[0] == "login" && args[1] == "--status":
			b, _ := os.ReadFile(filepath.Join(profileDir, ".gemini", "marker.txt"))
			return []byte("Signed in as " + string(b) + " (Google OAuth).\n"), nil
		case len(args) == 2 && args[0] == "usage" && args[1] == "--json":
			return agyUsageSampleJSON(0.8, 0.5, 1.0, 0.7, now.Add(2*time.Hour), now.Add(5*24*time.Hour)), nil
		default:
			return nil, fmt.Errorf("unexpected args: %v", args)
		}
	}

	saved, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{Label: "orig"})
	if err != nil {
		t.Fatalf("initial login failed: %v", err)
	}
	origDir, _ := c.agyProfileDir(saved.Record.AgyProfile)

	loginEmail = "different@gmail.com"
	if _, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{Selector: "agy:orig"}); err == nil || !strings.Contains(err.Error(), "expected orig@gmail.com") {
		t.Fatalf("expected mismatch error on relink, got %v", err)
	}
	marker, err := os.ReadFile(filepath.Join(origDir, ".gemini", "marker.txt"))
	if err != nil || string(marker) != "orig@gmail.com" {
		t.Fatalf("expected existing profile dir left untouched, got marker=%q err=%v", string(marker), err)
	}
}

func TestCollectAgyProfileAuthError(t *testing.T) {
	now := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	c := newAgyTestConfig(t, now)
	c.Now = func() time.Time { return now }

	failUsage := false
	c.RunAgy = func(_ context.Context, profileDir string, args []string, _ AgyExecIO) ([]byte, error) {
		switch {
		case len(args) >= 1 && args[0] == "login" && !slices.Contains(args, "--status"):
			return nil, nil
		case len(args) == 2 && args[0] == "login" && args[1] == "--status":
			return []byte("Signed in as expired@gmail.com (Google OAuth).\n"), nil
		case len(args) == 2 && args[0] == "usage" && args[1] == "--json":
			if failUsage {
				return nil, errors.New("Error: Please sign in to view account usage.")
			}
			return agyUsageSampleJSON(0.9, 0.8, 1.0, 0.9, now.Add(3*time.Hour), now.Add(5*24*time.Hour)), nil
		default:
			return nil, fmt.Errorf("unexpected args: %v", args)
		}
	}

	if _, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{Label: "exp"}); err != nil {
		t.Fatal(err)
	}
	failUsage = true
	now = now.Add(MinFetchSpacing + time.Minute)
	snap, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect failed: %v", err)
	}
	if len(snap.Results) != 1 || !snap.Results[0].NeedsLogin {
		t.Fatalf("expected NeedsLogin=true on signed-out profile, got %+v", snap.Results)
	}
	health := HealthOf(snap.Results[0], now)
	if health.State != "expired" {
		t.Fatalf("expected HealthOf state=expired, got %+v", health)
	}
}

func TestParseAgyProfileHelpers(t *testing.T) {
	if got := parseAgyLoginStatusEmail("Signed in as dev@example.com (Google OAuth).\n"); got != "dev@example.com" {
		t.Fatalf("parseAgyLoginStatusEmail = %q", got)
	}
	if got := parseAgyLoginStatusEmail("Error: not signed in"); got != "" {
		t.Fatalf("expected empty email, got %q", got)
	}
	if _, err := parseAgyUsageJSON([]byte(`{"status":"ERROR","error":"denied"}`)); err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected error status failure, got %v", err)
	}
	if _, err := parseAgyUsageJSON([]byte(`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[]}}}`)); err == nil {
		t.Fatalf("expected empty buckets error")
	}

	t.Setenv("GEMINI_API_KEY", "secret-key")
	env := agyProfileEnv("/tmp/profile-1")
	hasHome := false
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if strings.EqualFold(k, "GEMINI_API_KEY") || strings.EqualFold(k, "GOOGLE_API_KEY") {
			t.Fatalf("expected API keys stripped from profile env, found %s", k)
		}
		if k == "HOME" && v == "/tmp/profile-1" {
			hasHome = true
		}
	}
	if !hasHome {
		t.Fatalf("expected HOME=/tmp/profile-1 in profile env")
	}
}
