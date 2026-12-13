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

func TestCollectAgyProfilePreservesNewerStatusLine(t *testing.T) {
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	getNow := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	setNow := func(ts time.Time) {
		clockMu.Lock()
		now = ts
		clockMu.Unlock()
	}
	advanceNow := func(d time.Duration) time.Time {
		clockMu.Lock()
		now = now.Add(d)
		ts := now
		clockMu.Unlock()
		return ts
	}

	c := newAgyTestConfig(t, now)
	c.Now = getNow

	var modeMu sync.Mutex
	mode := "initial"
	var hookSnapTime time.Time

	c.RunAgy = func(_ context.Context, _ string, args []string, _ AgyExecIO) ([]byte, error) {
		switch {
		case len(args) >= 1 && args[0] == "login" && !slices.Contains(args, "--status"):
			return nil, nil
		case len(args) == 2 && args[0] == "login" && args[1] == "--status":
			return []byte("Signed in as race@gmail.com (Google OAuth).\n"), nil
		case len(args) == 2 && args[0] == "usage" && args[1] == "--json":
			modeMu.Lock()
			curMode := mode
			modeMu.Unlock()
			switch curMode {
			case "initial":
				return agyUsageSampleJSON(0.9, 0.8, 1.0, 0.9, getNow().Add(3*time.Hour), getNow().Add(5*24*time.Hour)), nil
			case "concurrent_success":
				ts := advanceNow(2 * time.Second)
				modeMu.Lock()
				hookSnapTime = ts
				modeMu.Unlock()
				payload := fmt.Sprintf(`{"product":"antigravity","email":"race@gmail.com","plan_tier":"Ultra","quota":{"gemini-5h":{"remaining_fraction":0.42,"reset_time":%q}}}`, ts.Add(3*time.Hour).Format(time.RFC3339))
				if _, err := c.IngestAgyStatusLine([]byte(payload), ""); err != nil {
					return nil, err
				}
				advanceNow(time.Second)
				return agyUsageSampleJSON(0.9, 0.8, 1.0, 0.9, ts.Add(3*time.Hour), ts.Add(5*24*time.Hour)), nil
			case "concurrent_error":
				ts := advanceNow(2 * time.Second)
				modeMu.Lock()
				hookSnapTime = ts
				modeMu.Unlock()
				payload := fmt.Sprintf(`{"product":"antigravity","email":"race@gmail.com","plan_tier":"Ultra","quota":{"gemini-5h":{"remaining_fraction":0.25,"reset_time":%q}}}`, ts.Add(3*time.Hour).Format(time.RFC3339))
				if _, err := c.IngestAgyStatusLine([]byte(payload), ""); err != nil {
					return nil, err
				}
				advanceNow(time.Second)
				return nil, errors.New("Error: Please sign in to view account usage.")
			default:
				return nil, fmt.Errorf("unexpected mode %q", curMode)
			}
		default:
			return nil, fmt.Errorf("unexpected args: %v", args)
		}
	}

	saved, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{Label: "race"})
	if err != nil {
		t.Fatalf("LoginAgyProfile failed: %v", err)
	}
	key := saved.Record.StoreKey()

	// 1. Success path: statusLine arrives during poll; newer snapshot and FetchedAt must win.
	modeMu.Lock()
	mode = "concurrent_success"
	modeMu.Unlock()
	setNow(getNow().Add(MinFetchSpacing + time.Minute))

	snap, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect (success race) failed: %v", err)
	}
	if len(snap.Results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(snap.Results))
	}
	res := snap.Results[0]
	wantFetchedAt := hookSnapTime.UnixMilli()
	if res.FetchedAt != wantFetchedAt {
		t.Fatalf("expected FetchedAt=%d (newer statusLine), got %d", wantFetchedAt, res.FetchedAt)
	}
	ws := NormalizeWindows(res.Usage, getNow())
	if len(ws) == 0 || ws[0].Percent != 58 {
		t.Fatalf("expected newer statusLine reading (58%% used), got %+v", ws)
	}
	if cached := c.readCache()[key]; cached == nil || cached.FetchedAt != wantFetchedAt {
		t.Fatalf("expected cache FetchedAt=%d preserved, got %+v", wantFetchedAt, cached)
	}

	// 2. Error path: statusLine arrives during failing poll; newer snapshot must not be tainted.
	modeMu.Lock()
	mode = "concurrent_error"
	modeMu.Unlock()
	setNow(getNow().Add(MinFetchSpacing + time.Minute))

	snap2, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("Collect (error race) failed: %v", err)
	}
	if len(snap2.Results) != 1 {
		t.Fatalf("expected 1 result, got %d", len(snap2.Results))
	}
	res2 := snap2.Results[0]
	wantFetchedAt2 := hookSnapTime.UnixMilli()
	if res2.FetchedAt != wantFetchedAt2 || res2.Stale != "" || res2.Err != "" || res2.NeedsLogin {
		t.Fatalf("expected clean newer statusLine result (FetchedAt=%d), got FetchedAt=%d Stale=%q Err=%q NeedsLogin=%v",
			wantFetchedAt2, res2.FetchedAt, res2.Stale, res2.Err, res2.NeedsLogin)
	}
	ws2 := NormalizeWindows(res2.Usage, getNow())
	if len(ws2) == 0 || ws2[0].Percent != 75 {
		t.Fatalf("expected newer statusLine reading (75%% used), got %+v", ws2)
	}
	if cached := c.readCache()[key]; cached == nil || cached.FetchedAt != wantFetchedAt2 || cached.LastError != "" {
		t.Fatalf("expected clean cache entry without LastError, got %+v", cached)
	}
}

func TestCollectAgyProfileRolloverBoundedWhenUpstreamResetStale(t *testing.T) {
	t0 := time.Date(2026, 12, 10, 20, 0, 0, 0, time.UTC)
	now := t0
	c := newAgyTestConfig(t, now)
	c.Now = func() time.Time { return now }

	staleReset := t0.Add(2 * time.Minute)
	weeklyReset := t0.Add(5 * 24 * time.Hour)
	var usageCalls int

	c.RunAgy = func(_ context.Context, _ string, args []string, _ AgyExecIO) ([]byte, error) {
		switch {
		case len(args) >= 1 && args[0] == "login" && !slices.Contains(args, "--status"):
			return nil, nil
		case len(args) == 2 && args[0] == "login" && args[1] == "--status":
			return []byte("Signed in as stale-reset@gmail.com (Google OAuth).\n"), nil
		case len(args) == 2 && args[0] == "usage" && args[1] == "--json":
			usageCalls++
			return agyUsageSampleJSON(0.8, 0.6, 1.0, 0.9, staleReset, weeklyReset), nil
		default:
			return nil, fmt.Errorf("unexpected args: %v", args)
		}
	}

	if _, err := c.LoginAgyProfile(context.Background(), AgyLoginOptions{Label: "bounded"}); err != nil {
		t.Fatalf("LoginAgyProfile failed: %v", err)
	}
	usageCalls = 0

	// 1. Advance past reset_time: first Collect triggers one rollover poll even though upstream still returns staleReset.
	now = t0.Add(2*time.Minute + 30*time.Second)
	snap1, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("first Collect failed: %v", err)
	}
	if usageCalls != 1 {
		t.Fatalf("expected 1 rollover poll, got %d", usageCalls)
	}
	if len(snap1.Results) != 1 || snap1.Results[0].Stale != "" {
		t.Fatalf("expected fresh non-stale result after rollover poll, got %+v", snap1.Results)
	}
	ws1 := NormalizeWindows(snap1.Results[0].Usage, now)
	if len(ws1) == 0 || ws1[0].Key != "gemini-5h" || ws1[0].Percent != 20 || ws1[0].ResetsAt != "" {
		t.Fatalf("expected gemini-5h to keep 20%% used with empty ResetsAt on fresh elapsed reset, got %+v", ws1)
	}

	// 2. Subsequent Collect within MinFetchSpacing must NOT re-poll or mark stale despite upstream's elapsed reset_time.
	now = t0.Add(2*time.Minute + 35*time.Second)
	snap2, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}})
	if err != nil {
		t.Fatalf("second Collect failed: %v", err)
	}
	if usageCalls != 1 {
		t.Fatalf("expected 0 additional polls within MinFetchSpacing, got total=%d", usageCalls)
	}
	if len(snap2.Results) != 1 || snap2.Results[0].Stale != "" {
		t.Fatalf("expected non-stale cached result within MinFetchSpacing, got %+v", snap2.Results)
	}
	ws2 := NormalizeWindows(snap2.Results[0].Usage, now)
	if len(ws2) == 0 || ws2[0].Key != "gemini-5h" || ws2[0].Percent != 20 || ws2[0].ResetsAt != "" {
		t.Fatalf("expected cached gemini-5h to keep 20%% used with empty ResetsAt, got %+v", ws2)
	}

	// 3. Once MinFetchSpacing elapses, Collect polls again normally.
	now = t0.Add(2*time.Minute + 30*time.Second + MinFetchSpacing + time.Second)
	if _, err := c.Collect(context.Background(), CollectOptions{Providers: []Provider{Antigravity}}); err != nil {
		t.Fatalf("third Collect failed: %v", err)
	}
	if usageCalls != 2 {
		t.Fatalf("expected poll after MinFetchSpacing elapsed, got total=%d", usageCalls)
	}
}

func TestAgyHomeRecordedForStatusLineAndProfile(t *testing.T) {
	c := newAgyTestConfig(t, time.Date(2026, 12, 13, 16, 0, 0, 0, time.UTC))
	customHome := filepath.Join(t.TempDir(), "agy-home-alt")
	t.Setenv("HOME", customHome)

	payload := []byte(`{"email":"alt@gmail.com","plan_tier":"Google AI Ultra","quota":{"gemini-5h":{"remaining_fraction":0.8}}}`)
	saved, err := c.IngestAgyStatusLine(payload, "alt")
	if err != nil {
		t.Fatalf("IngestAgyStatusLine failed: %v", err)
	}
	if saved == nil || saved.Record.AgyHome != customHome {
		t.Fatalf("expected AgyHome=%q on ingest, got %+v", customHome, saved)
	}

	idx, err := c.LoadIndex()
	if err != nil {
		t.Fatalf("LoadIndex failed: %v", err)
	}
	recs, err := c.LoadRecords(idx)
	if err != nil {
		t.Fatalf("LoadRecords failed: %v", err)
	}
	if len(recs) != 1 || recs[0].AgyHome != customHome {
		t.Fatalf("expected LoadRecords to preserve AgyHome=%q, got %+v", customHome, recs)
	}

	env := agyProfileEnv(customHome)
	if !slices.Contains(env, "HOME="+customHome) || !slices.Contains(env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1") {
		t.Fatalf("expected agyProfileEnv to set isolated HOME and AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1, got %v", env)
	}

	// Legacy profile with .gemini/antigravity-unified-session omits AGY_CLI_FORCE_FILE_TOKEN_STORAGE.
	if err := os.MkdirAll(filepath.Join(customHome, ".gemini"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(customHome, ".gemini", "antigravity-unified-session"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyEnv := agyProfileEnv(customHome)
	if slices.Contains(legacyEnv, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1") {
		t.Fatalf("expected legacy profile to omit AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1, got %v", legacyEnv)
	}
}
