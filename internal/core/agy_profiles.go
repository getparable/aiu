package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const agyProfileTimeout = 20 * time.Second

// AgyExecIO attaches standard streams when invoking interactive `agy` subcommands
// such as `agy login`.
type AgyExecIO struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer
}

// AgyLoginOptions configures `aiu login --agy` using an isolated HOME directory
// so `agy` itself manages its Google OAuth credentials without touching the
// user's primary ~/.gemini login or storing Google tokens inside AIU.
type AgyLoginOptions struct {
	Label     string
	Selector  string
	NoBrowser bool
	Stdin     io.Reader
	Stdout    io.Writer
	Stderr    io.Writer
}

var (
	agyLoginEmailRe = regexp.MustCompile(`(?i)signed in as\s+([^\s()]+@[^\s()]+)`)
	agyAuthErrRe    = regexp.MustCompile(`(?i)not signed in|please sign in|sign in to view|unauthenticated|invalid_grant|login expired|401`)
)

func (c *Config) agyProfilesDir() string {
	return filepath.Join(c.Dir, "agy-profiles")
}

func (c *Config) agyProfileDir(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" || trimmed == "." || trimmed == ".." || strings.ContainsAny(trimmed, `/\`) {
		return "", fmt.Errorf("invalid Antigravity profile name %q", name)
	}
	return filepath.Join(c.agyProfilesDir(), trimmed), nil
}

func agyProfileName(email string) string {
	norm := strings.ToLower(strings.TrimSpace(email))
	sum := sha256.Sum256([]byte(norm))
	hash := hex.EncodeToString(sum[:4])
	local, _, _ := strings.Cut(norm, "@")
	var slug strings.Builder
	for _, r := range local {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			slug.WriteRune(r)
			if slug.Len() >= 24 {
				break
			}
		}
	}
	prefix := strings.Trim(slug.String(), "-_")
	if prefix == "" {
		prefix = "profile"
	}
	return prefix + "-" + hash
}

func (c *Config) agyExecutable() (string, error) {
	if c.AgyBinary != "" {
		return exec.LookPath(c.AgyBinary)
	}
	if binary, err := exec.LookPath("agy"); err == nil {
		return binary, nil
	}
	// Finder-launched apps do not inherit the user's interactive shell PATH.
	home, _ := os.UserHomeDir()
	candidates := []string{
		filepath.Join(home, ".local", "bin", "agy"),
		filepath.Join(home, ".gemini", "antigravity-cli", "bin", "agy"),
		"/opt/homebrew/bin/agy",
		"/usr/local/bin/agy",
	}
	for _, path := range candidates {
		if binary, err := exec.LookPath(path); err == nil {
			return binary, nil
		}
	}
	return "", exec.ErrNotFound
}

func agyProfileEnv(profileDir string) []string {
	var env []string
	for _, kv := range os.Environ() {
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "HOME", "USERPROFILE", "GEMINI_API_KEY", "GOOGLE_API_KEY", "AGY_CLI_FORCE_FILE_TOKEN_STORAGE":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+profileDir)
	// Force file-based token storage inside isolated profile dirs so macOS never
	// pops up "Keychain Not Found" when HOME lacks Library/Keychains. Preserve
	// compatibility with profiles created before this flag was set (which wrote
	// the legacy .gemini/antigravity-unified-session marker instead).
	legacySession := filepath.Join(profileDir, ".gemini", "antigravity-unified-session")
	fileSession := filepath.Join(profileDir, ".gemini", "antigravity-cli", "antigravity-oauth-token-unified-session")
	useForceFile := true
	if _, err := os.Stat(legacySession); err == nil {
		if _, err := os.Stat(fileSession); os.IsNotExist(err) {
			useForceFile = false
		}
	}
	if useForceFile {
		env = append(env, "AGY_CLI_FORCE_FILE_TOKEN_STORAGE=1")
	}
	if runtime.GOOS == "windows" {
		env = append(env, "USERPROFILE="+profileDir)
	}
	return env
}

func (c *Config) runAgy(ctx context.Context, profileDir string, args []string, streams AgyExecIO, interactive bool) ([]byte, error) {
	if c.RunAgy != nil {
		return c.RunAgy(ctx, profileDir, args, streams)
	}
	binary, err := c.agyExecutable()
	if err != nil {
		return nil, errors.New("Antigravity CLI (`agy`) not found on PATH — install `agy` first or set AIU_AGY_BIN")
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = agyProfileEnv(profileDir)
	cmd.WaitDelay = time.Second
	if interactive {
		cmd.Stdin = streams.Stdin
		cmd.Stdout = streams.Stdout
		cmd.Stderr = streams.Stderr
		if err := cmd.Run(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	detachFromTerminalSignals(cmd)
	err = cmd.Run()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(stdout.String())
		}
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("%s", firstLine(msg))
		}
		return stdout.Bytes(), err
	}
	return stdout.Bytes(), nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return strings.TrimSpace(s[:i])
	}
	return s
}

func parseAgyLoginStatusEmail(output string) string {
	m := agyLoginEmailRe.FindStringSubmatch(output)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimRight(strings.TrimSpace(m[1]), ".,;:")
}

type agyCLIUsageResponse struct {
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string   `json:"id"`
					Window            string   `json:"window"`
					RemainingFraction *float64 `json:"remaining_fraction"`
					RemainingAmount   *float64 `json:"remaining_amount"`
					ResetTime         string   `json:"reset_time"`
					ResetInSeconds    *float64 `json:"reset_in_seconds"`
					Disabled          bool     `json:"disabled"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

func parseAgyUsageJSON(raw []byte) (map[string]AgyQuotaBucket, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, errors.New("agy usage returned empty output")
	}
	var resp agyCLIUsageResponse
	if err := json.Unmarshal(trimmed, &resp); err != nil {
		return nil, fmt.Errorf("cannot parse agy usage JSON: %w", err)
	}
	if resp.Status != "" && !strings.EqualFold(resp.Status, "SUCCESS") {
		if resp.Error != "" {
			return nil, errors.New(resp.Error)
		}
		return nil, fmt.Errorf("agy usage returned status %q", resp.Status)
	}
	quota := map[string]AgyQuotaBucket{}
	for _, g := range resp.Command.Data.Groups {
		for _, b := range g.Buckets {
			id := strings.TrimSpace(b.ID)
			if id == "" {
				continue
			}
			quota[id] = AgyQuotaBucket{
				RemainingFraction: b.RemainingFraction,
				RemainingAmount:   b.RemainingAmount,
				ResetTime:         strings.TrimSpace(b.ResetTime),
				ResetInSeconds:    b.ResetInSeconds,
				Disabled:          b.Disabled,
			}
		}
	}
	if len(quota) == 0 {
		return nil, errors.New("agy usage returned no quota buckets")
	}
	return quota, nil
}

func isAgyAuthError(msg string) bool {
	return msg != "" && agyAuthErrRe.MatchString(msg)
}

// LoginAgyProfile signs in to an Antigravity account inside an isolated HOME
// directory under <Dir>/agy-profiles/ using the official `agy login` CLI, then
// captures its initial quota snapshot via `agy usage --json`. AIU never reads
// or stores Google OAuth tokens and never touches ~/.gemini.
func (c *Config) LoginAgyProfile(ctx context.Context, opts AgyLoginOptions) (*SavedAccount, error) {
	var target *IndexEntry
	if opts.Selector != "" {
		_, entry, err := c.FindAccount(opts.Selector, Antigravity)
		if err != nil {
			return nil, err
		}
		if entry.Provider != Antigravity {
			return nil, fmt.Errorf("%s is not an Antigravity account", entry.Describe())
		}
		target = entry
	}

	profilesDir := c.agyProfilesDir()
	if err := os.MkdirAll(profilesDir, 0o700); err != nil {
		return nil, err
	}
	_ = os.Chmod(profilesDir, 0o700)

	stagingDir, err := os.MkdirTemp(profilesDir, ".tmp-*")
	if err != nil {
		return nil, err
	}
	_ = os.Chmod(stagingDir, 0o700)
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			_ = os.RemoveAll(stagingDir)
		}
	}()

	loginArgs := []string{"login"}
	if opts.NoBrowser {
		loginArgs = append(loginArgs, "--no-browser")
	}
	if _, err := c.runAgy(ctx, stagingDir, loginArgs, AgyExecIO{
		Stdin:  opts.Stdin,
		Stdout: opts.Stdout,
		Stderr: opts.Stderr,
	}, true); err != nil {
		return nil, fmt.Errorf("agy login failed: %w", err)
	}

	statusCtx, cancelStatus := context.WithTimeout(ctx, agyProfileTimeout)
	defer cancelStatus()
	statusOut, err := c.runAgy(statusCtx, stagingDir, []string{"login", "--status"}, AgyExecIO{}, false)
	if err != nil {
		return nil, fmt.Errorf("could not verify Antigravity sign-in: %w", err)
	}
	email := parseAgyLoginStatusEmail(string(statusOut))
	if email == "" {
		return nil, errors.New("agy login completed but `agy login --status` did not report an email address")
	}
	if target != nil && !strings.EqualFold(email, target.Email) {
		return nil, fmt.Errorf("relink signed in as %s, expected %s; existing profile was left untouched", email, target.Email)
	}

	profileName := agyProfileName(email)
	if target != nil && target.AgyProfile != "" {
		profileName = target.AgyProfile
	}
	finalDir, err := c.agyProfileDir(profileName)
	if err != nil {
		return nil, err
	}
	if err := replaceDirectory(stagingDir, finalDir); err != nil {
		return nil, fmt.Errorf("save Antigravity profile: %w", err)
	}
	cleanupStaging = false

	label := strings.TrimSpace(opts.Label)
	saved, err := c.upsertAgyProfileAccount(email, label, profileName)
	if err != nil {
		return nil, err
	}

	_ = c.withCacheLock(func(data cache) bool {
		e := data[saved.Record.StoreKey()]
		if e == nil || e.LastError == "" {
			return false
		}
		e.LastError = ""
		e.AttemptedAt = 0
		return true
	})

	// Best-effort initial usage fetch so `aiu` immediately has live windows.
	pollStartMs := c.now().UnixMilli()
	usageCtx, cancelUsage := context.WithTimeout(ctx, agyProfileTimeout)
	defer cancelUsage()
	if quota, usageErr := c.fetchAgyProfileUsage(usageCtx, finalDir); usageErr == nil {
		_, _, _ = c.storeAgyProfileUsage(saved.Record, quota, pollStartMs, c.now().UTC())
	} else {
		c.Warn(fmt.Sprintf("signed in to %s, but initial `agy usage` check failed: %v", email, usageErr))
	}

	return saved, nil
}

// replaceDirectory moves stagingDir to finalDir safely across Unix and Windows,
// restoring the previous directory if renaming the new one fails.
func replaceDirectory(stagingDir, finalDir string) error {
	var backupDir string
	if _, err := os.Stat(finalDir); err == nil {
		backupDir = finalDir + ".bak-" + fmt.Sprintf("%d", time.Now().UnixNano())
		if err := os.Rename(finalDir, backupDir); err != nil {
			return err
		}
	}
	if err := os.Rename(stagingDir, finalDir); err != nil {
		if backupDir != "" {
			_ = os.Rename(backupDir, finalDir)
		}
		return err
	}
	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

func (c *Config) upsertAgyProfileAccount(email, label, profileName string) (*SavedAccount, error) {
	var saved *SavedAccount
	err := withFileLock(c.indexLockFile(), func() error {
		idx, err := c.LoadIndex()
		if err != nil {
			return err
		}
		removeIgnoredAgy(idx, email)
		var existing *IndexEntry
		for _, e := range idx.Accounts {
			if e.Provider == Antigravity && strings.EqualFold(e.Email, email) && e.Org == "" {
				existing = e
				break
			}
		}
		effectiveLabel := label
		if effectiveLabel == "" && existing != nil {
			effectiveLabel = existing.Label
		}
		if effectiveLabel == "" {
			effectiveLabel = autoLabel(idx, Antigravity, existing, email, "")
		}
		effectivePlan := ""
		if existing != nil {
			effectivePlan = existing.PlanType
			existing.Email = email
			existing.Label = effectiveLabel
			existing.AgyProfile = profileName
		} else {
			idx.Accounts = append(idx.Accounts, &IndexEntry{
				Email:      email,
				Label:      effectiveLabel,
				Provider:   Antigravity,
				AgyProfile: profileName,
				AddedAt:    c.now().UTC().Format(time.RFC3339),
			})
		}
		if err := c.saveIndex(idx); err != nil {
			return err
		}
		profileDir, _ := c.agyProfileDir(profileName)
		saved = &SavedAccount{
			Record: &Record{
				Provider:   Antigravity,
				Email:      email,
				Label:      effectiveLabel,
				PlanType:   effectivePlan,
				AgyProfile: profileName,
				AgyHome:    profileDir,
				Source:     "agy-profile",
			},
			IsNew: existing == nil,
		}
		return nil
	})
	return saved, err
}

func (c *Config) removeAgyProfileDir(profileName string) {
	if strings.TrimSpace(profileName) == "" {
		return
	}
	dir, err := c.agyProfileDir(profileName)
	if err != nil {
		return
	}
	_ = os.RemoveAll(dir)
}

func (c *Config) fetchAgyProfileUsage(ctx context.Context, profileDir string) (map[string]AgyQuotaBucket, error) {
	out, err := c.runAgy(ctx, profileDir, []string{"usage", "--json"}, AgyExecIO{}, false)
	if err != nil {
		return nil, err
	}
	return parseAgyUsageJSON(out)
}

// agyRolledOverSince reports whether any quota bucket in raw reset strictly after
// fetchedAtMs and at or before now, keeping rollover polling bounded when upstream
// still reports an already-elapsed reset_time.
func agyRolledOverSince(raw json.RawMessage, fetchedAtMs int64, now time.Time) bool {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return false
	}
	quota := obj(body["quota"])
	if len(quota) == 0 {
		return false
	}
	envFetchedAt, _ := time.Parse(time.RFC3339Nano, str(body["fetched_at"]))
	if fetchedAtMs <= 0 && !envFetchedAt.IsZero() {
		fetchedAtMs = envFetchedAt.UnixMilli()
	}
	for _, v := range quota {
		b := obj(v)
		if b == nil {
			continue
		}
		if _, hasFrac := num(b["remaining_fraction"]); !hasFrac {
			continue
		}
		at, ok := agyBucketResetTime(b, envFetchedAt)
		if !ok || at.After(now) {
			continue
		}
		if fetchedAtMs > 0 && at.UnixMilli() <= fetchedAtMs {
			continue
		}
		return true
	}
	return false
}

func (c *Config) storeAgyProfileUsage(r *Record, quota map[string]AgyQuotaBucket, pollStartMs int64, completedAt time.Time) (json.RawMessage, int64, error) {
	completedMs := max(completedAt.UnixMilli(), pollStartMs)
	key := r.StoreKey()
	var outUsage json.RawMessage
	var outFetchedAt int64
	err := c.withCacheLock(func(data cache) bool {
		e := data[key]
		if e != nil && len(e.Usage) > 0 && e.FetchedAt > pollStartMs {
			outUsage, outFetchedAt = e.Usage, e.FetchedAt
			return false
		}
		if e == nil {
			e = &cacheEntry{}
		}
		planTier := r.PlanType
		if planTier == "" && len(e.Usage) > 0 {
			var prev agyUsageEnvelope
			if json.Unmarshal(e.Usage, &prev) == nil {
				planTier = prev.PlanTier
			}
		}
		env := agyUsageEnvelope{
			Source:    agyUsageSource,
			PlanTier:  planTier,
			FetchedAt: msToTime(completedMs).UTC().Format(time.RFC3339Nano),
			Quota:     quota,
		}
		raw, err := json.Marshal(env)
		if err != nil {
			return false
		}
		e.Usage = raw
		e.FetchedAt = completedMs
		e.AttemptedAt = max(e.AttemptedAt, completedMs)
		e.LastError = ""
		data[key] = e
		outUsage, outFetchedAt = raw, completedMs
		return true
	})
	return outUsage, outFetchedAt, err
}

func (c *Config) claimAgyProfilePoll(key string, now time.Time) (bool, cacheEntry) {
	nowMs := now.UnixMilli()
	var shouldPoll bool
	var snapshot cacheEntry
	err := c.withCacheLock(func(data cache) bool {
		e := data[key]
		if e != nil {
			snapshot = *e
			rolled := len(e.Usage) > 0 && agyRolledOverSince(e.Usage, e.FetchedAt, now)
			if len(e.Usage) > 0 && e.FetchedAt > 0 && nowMs-e.FetchedAt < MinFetchSpacing.Milliseconds() && !rolled {
				return false
			}
			if e.AttemptedAt > 0 && nowMs-e.AttemptedAt < MinFetchSpacing.Milliseconds() && (!rolled || e.AttemptedAt > e.FetchedAt) {
				return false
			}
		} else {
			e = &cacheEntry{}
			data[key] = e
		}
		e.AttemptedAt = nowMs
		shouldPoll = true
		return true
	})
	if err != nil {
		// If the cache lock itself timed out, serve whatever we read without hammering `agy`.
		return false, snapshot
	}
	return shouldPoll, snapshot
}

func (c *Config) fillAgyProfileResult(ctx context.Context, res *Result, cached *cacheEntry) {
	pollStart := c.now()
	pollStartMs := pollStart.UnixMilli()
	if cached != nil && len(cached.Usage) > 0 && cached.FetchedAt > 0 && cached.LastError == "" &&
		pollStartMs-cached.FetchedAt < MinFetchSpacing.Milliseconds() && !agyRolledOverSince(cached.Usage, cached.FetchedAt, pollStart) {
		res.Usage, res.FetchedAt = cached.Usage, cached.FetchedAt
		return
	}

	key := res.Record.StoreKey()
	shouldPoll, prev := c.claimAgyProfilePoll(key, pollStart)
	if !shouldPoll {
		if len(prev.Usage) > 0 {
			res.Usage, res.FetchedAt = prev.Usage, prev.FetchedAt
			if prev.LastError != "" {
				res.Stale = prev.LastError
				res.NeedsLogin = isAgyAuthError(prev.LastError)
			} else if agyRolledOverSince(prev.Usage, prev.FetchedAt, pollStart) {
				res.Stale = "window reset since last agy reading"
			}
			return
		}
		if prev.LastError != "" {
			res.Err = prev.LastError
			res.NeedsLogin = isAgyAuthError(prev.LastError)
			return
		}
		res.Stale = "waiting for agy profile reading"
		return
	}

	profileDir, err := c.agyProfileDir(res.Record.AgyProfile)
	if err == nil {
		if info, statErr := os.Stat(profileDir); statErr != nil || !info.IsDir() {
			err = errors.New("agy profile is not signed in — run `aiu login --agy`")
		}
	}
	var quota map[string]AgyQuotaBucket
	if err == nil {
		pollCtx, cancel := context.WithTimeout(ctx, agyProfileTimeout)
		quota, err = c.fetchAgyProfileUsage(pollCtx, profileDir)
		cancel()
	}
	if err != nil {
		if ctx.Err() != nil {
			if len(prev.Usage) > 0 {
				res.Usage, res.FetchedAt = prev.Usage, prev.FetchedAt
			}
			return
		}
		msg := Redact(err.Error())
		var newerUsage, fallbackUsage json.RawMessage
		var newerFetchedAt, fallbackFetchedAt int64
		var preservedNewer bool
		lockErr := c.withCacheLock(func(data cache) bool {
			e := data[key]
			if e != nil && len(e.Usage) > 0 && e.FetchedAt > pollStartMs {
				preservedNewer = true
				newerUsage, newerFetchedAt = e.Usage, e.FetchedAt
				return false
			}
			if e == nil {
				e = &cacheEntry{}
			}
			completedMs := max(c.now().UnixMilli(), pollStartMs)
			e.AttemptedAt = max(e.AttemptedAt, completedMs)
			e.LastError = msg
			data[key] = e
			if len(e.Usage) > 0 {
				fallbackUsage, fallbackFetchedAt = e.Usage, e.FetchedAt
			}
			return true
		})
		if preservedNewer {
			res.Usage, res.FetchedAt = newerUsage, newerFetchedAt
			return
		}
		if lockErr != nil {
			c.Warn("could not update the usage cache: " + lockErr.Error())
			if len(prev.Usage) > 0 {
				fallbackUsage, fallbackFetchedAt = prev.Usage, prev.FetchedAt
			}
		}
		authErr := isAgyAuthError(msg)
		if len(fallbackUsage) > 0 {
			res.Usage, res.FetchedAt = fallbackUsage, fallbackFetchedAt
			res.Stale = msg
			res.NeedsLogin = authErr
			return
		}
		res.Err = msg
		res.NeedsLogin = authErr
		return
	}

	completedAt := c.now().UTC()
	if usage, fetchedAt, storeErr := c.storeAgyProfileUsage(res.Record, quota, pollStartMs, completedAt); storeErr == nil && len(usage) > 0 {
		res.Usage, res.FetchedAt = usage, fetchedAt
		return
	}
	completedMs := max(completedAt.UnixMilli(), pollStartMs)
	env := agyUsageEnvelope{
		Source:    agyUsageSource,
		PlanTier:  res.Record.PlanType,
		FetchedAt: msToTime(completedMs).UTC().Format(time.RFC3339Nano),
		Quota:     quota,
	}
	if raw, marshalErr := json.Marshal(env); marshalErr == nil {
		res.Usage, res.FetchedAt = raw, completedMs
	}
}
