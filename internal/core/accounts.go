package core

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// SavedAccount is the outcome of adding or re-adding an account.
type SavedAccount struct {
	Record *Record
	IsNew  bool
}

// persistAccount identifies a token set, then stores it and indexes the account.
func (c *Config) persistAccount(ctx context.Context, working *Record, label, source string, mergeClaudeJSON bool) (*SavedAccount, error) {
	return c.persistAccountFor(ctx, working, label, source, mergeClaudeJSON, nil)
}

func (c *Config) persistAccountFor(ctx context.Context, working *Record, label, source string, mergeClaudeJSON bool, target *IndexEntry) (*SavedAccount, error) {
	var email, org, orgName string
	profile := map[string]any{}
	if working.Provider == Codex {
		id := codexIdentity(working.IDToken, working.AccountID)
		if id.Email == "" {
			return nil, errors.New("the Codex login did not include an email address in its id_token")
		}
		email, org = id.Email, id.AccountID
		profile["emailAddress"] = email
	} else {
		var err error
		email, profile, err = c.fetchClaudeProfile(ctx, working.AccessToken)
		if err != nil {
			return nil, err
		}
		org, orgName = str(profile["organizationUuid"]), str(profile["organizationName"])
		if mergeClaudeJSON {
			// Claude Code's cached block is only the same account when the address and
			// the organization both match: one address can hold several organizations.
			cached := c.claudeCachedAccount()
			if str(cached["emailAddress"]) == email && (org == "" || str(cached["organizationUuid"]) == org) {
				for _, k := range profileFields {
					if v := cached[k]; v != nil {
						profile[k] = v
					}
				}
				org = firstNonEmpty(org, str(cached["organizationUuid"]))
				orgName = firstNonEmpty(orgName, str(cached["organizationName"]))
			}
		}
	}

	if target != nil && (target.Provider != working.Provider || target.Email != email || target.Org != org) {
		return nil, fmt.Errorf("browser signed in to a different account or organization; relink %s using its browser session, or copy the sign-in link into a private window", target.Describe())
	}
	idx, err := c.LoadIndex()
	if err != nil {
		return nil, err
	}
	var existing *IndexEntry
	for _, e := range idx.Accounts {
		if e.Email == email && e.Provider == working.Provider && e.Org == org {
			existing = e
		}
	}
	if target != nil && existing == nil {
		return nil, errors.New("the account was removed while signing in; add it again to track it")
	}
	if label == "" && existing != nil {
		label = existing.Label
	}
	if label == "" {
		label = autoLabel(idx, working.Provider, existing, email, orgName)
	} else if taken(idx, working.Provider, existing, label) {
		c.Warn(fmt.Sprintf("label %q is already used for this provider — pass --label to tell the two apart", label))
	}

	key := storeKey(working.Provider, email, org)
	previous, _ := c.tokenGet(key)
	now := c.now().UnixMilli()
	rec := *working
	rec.Email, rec.Label, rec.Profile, rec.UpdatedAt = email, label, profile, now
	rec.OrgUUID, rec.OrgName = org, orgName
	rec.Source = firstNonEmpty(source, rec.Source)
	rec.CapturedAt = now
	if previous != nil {
		if previous.CapturedAt > 0 {
			rec.CapturedAt = previous.CapturedAt
		}
		rec.SubscriptionType = firstNonEmpty(rec.SubscriptionType, previous.SubscriptionType)
		rec.RateLimitTier = firstNonEmpty(rec.RateLimitTier, previous.RateLimitTier)
	}
	if err := c.tokenSet(key, &rec); err != nil {
		return nil, err
	}
	isNew := existing == nil
	if err := withFileLock(c.indexLockFile(), func() error {
		latest, err := c.LoadIndex()
		if err != nil {
			return err
		}
		var cur *IndexEntry
		for _, e := range latest.Accounts {
			if e.Email == email && e.Provider == working.Provider && e.Org == org {
				cur = e
			}
		}
		if target != nil && cur == nil {
			return errors.New("the account was removed while signing in; add it again to track it")
		}
		isNew = cur == nil
		if cur != nil {
			cur.Label, cur.Org, cur.OrgName = label, org, firstNonEmpty(orgName, cur.OrgName)
		} else {
			latest.Accounts = append(latest.Accounts, &IndexEntry{
				Email: email, Label: label, Org: org, OrgName: orgName,
				Provider: working.Provider, AddedAt: time.Now().UTC().Format(time.RFC3339),
			})
		}
		return c.saveIndex(latest)
	}); err != nil {
		return nil, err
	}
	return &SavedAccount{Record: &rec, IsNew: isNew}, nil
}

// CaptureClaudeCode adds the account Claude Code is signed in as, sharing its token
// chain rather than minting a second grant.
func (c *Config) CaptureClaudeCode(ctx context.Context, label string) (*SavedAccount, error) {
	live, err := c.readClaudeCode()
	if err != nil {
		return nil, err
	}
	if live == nil {
		return nil, errors.New("no Claude Code login found — sign in with `claude` first, or use `aiu login`")
	}
	working := claudeRecordFromLive(live)
	if working.IsExpired(c.now(), refreshMargin) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Once rotation starts, a cancelled frontend must wait for its replacement
		// to be handed back and stored, just as it does for browser login.
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		// This is Claude Code's own token: spend and hand it back under its
		// refresh lock, so Claude Code cannot spend it too.
		err := c.withClaudeRefreshLock(func() error {
			// Claude Code may have refreshed while we waited for its lock; its
			// current login is the one being added, and may need no refresh now.
			current, err := c.readClaudeCode()
			if err != nil {
				return err
			}
			if current != nil && current.refreshToken() != working.RefreshToken {
				working = claudeRecordFromLive(current)
				if !working.IsExpired(c.now(), refreshMargin) {
					return nil
				}
			}
			spent := working.RefreshToken
			fresh, err := c.refreshClaude(ctx, spent)
			if err != nil {
				return err
			}
			working.AccessToken, working.RefreshToken, working.ExpiresAt = fresh.AccessToken, fresh.RefreshToken, fresh.ExpiresAt
			if fresh.RefreshTokenExpiresAt > 0 {
				working.RefreshTokenExpiresAt = fresh.RefreshTokenExpiresAt
			}
			if fresh.Scopes != nil {
				working.Scopes = fresh.Scopes
			}
			if _, err := c.handBackClaudeHeld(spent, working); err != nil {
				return fmt.Errorf("refreshed Claude Code's token but could not save its replacement: %w", err)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	saved, err := c.persistAccount(ctx, working, label, "claude-code", true)
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// claudeRecordFromLive is the unsaved record for the login Claude Code holds.
func claudeRecordFromLive(live *LiveClaude) *Record {
	r := &Record{
		Provider:              Claude,
		AccessToken:           live.accessToken(),
		RefreshToken:          live.refreshToken(),
		ExpiresAt:             live.int64Field("expiresAt"),
		RefreshTokenExpiresAt: live.int64Field("refreshTokenExpiresAt"),
		SubscriptionType:      str(live.OAuth["subscriptionType"]),
		RateLimitTier:         str(live.OAuth["rateLimitTier"]),
	}
	if scopes, ok := live.OAuth["scopes"].([]any); ok {
		for _, s := range scopes {
			r.Scopes = append(r.Scopes, str(s))
		}
	}
	return r
}

// CaptureCodex adds the account Codex is signed in as.
func (c *Config) CaptureCodex(ctx context.Context, label string) (*SavedAccount, error) {
	live := c.ReadCodexAuth()
	if live == nil {
		return nil, fmt.Errorf("no Codex login found (%s) — run `codex login` first, or use `aiu login --codex`", c.codexAuthFile())
	}
	if mode := str(live.Doc["auth_mode"]); mode != "" && mode != "chatgpt" {
		return nil, fmt.Errorf("Codex is signed in with %s, not a ChatGPT login — only ChatGPT logins carry usage limits", mode)
	}
	working := codexRecordFromLive(live)
	if working.IsExpired(c.now(), refreshMargin) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		spent := working.RefreshToken
		fresh, err := c.refreshCodex(ctx, working)
		if err != nil {
			return nil, err
		}
		working = fresh
		if _, err := c.handBackCodex(spent, working); err != nil {
			return nil, fmt.Errorf("refreshed Codex's token but could not save its replacement: %w", err)
		}
	}
	saved, err := c.persistAccount(ctx, working, label, "codex-cli", false)
	if err != nil {
		return nil, err
	}
	return saved, nil
}

// personalOrg matches what Claude calls an individual's own organization.
var personalOrg = regexp.MustCompile(`(?i)'s Organization$`)

// autoLabel names an account without asking: the address' local part, and when that is
// already taken by another organization, the organization itself. Whatever the browser
// signed in as decides the name, so `aiu login` never needs --label.
func autoLabel(idx *Index, p Provider, self *IndexEntry, email, orgName string) string {
	base, _, _ := strings.Cut(email, "@")
	if !taken(idx, p, self, base) {
		return base
	}
	candidate := base + "-personal"
	if orgName != "" && !personalOrg.MatchString(orgName) {
		if s := slug(orgName); s != "" {
			candidate = s
		}
	}
	if !taken(idx, p, self, candidate) {
		return candidate
	}
	for n := 2; ; n++ {
		numbered := fmt.Sprintf("%s-%d", candidate, n)
		if !taken(idx, p, self, numbered) {
			return numbered
		}
	}
}

// taken reports whether another account of this provider already uses the label.
func taken(idx *Index, p Provider, self *IndexEntry, label string) bool {
	for _, e := range idx.Accounts {
		if e != self && e.Provider == p && e.Label == label {
			return true
		}
	}
	return false
}

var nonWord = regexp.MustCompile(`[^a-z0-9]+`)

// slug turns an organization name into a label: "Threefold Inc." → "threefold-inc".
func slug(name string) string {
	return strings.Trim(nonWord.ReplaceAllString(strings.ToLower(name), "-"), "-")
}

var prefixed = regexp.MustCompile(`(?i)^(claude|codex|antigravity|agy):(.+)$`)

// FindAccount resolves an email or label. A claude:/codex:/agy: prefix (or provider)
// narrows the search; a name tracked for both providers is an error, not a guess.
// The full key a listing prints — provider:email#organization — also resolves, which
// is what front ends pass when one address holds several organizations.
func (c *Config) FindAccount(target string, provider Provider) (*Index, *IndexEntry, error) {
	name := target
	if m := prefixed.FindStringSubmatch(target); m != nil {
		if p, ok := ParseProvider(strings.ToLower(m[1])); ok {
			provider, name = p, m[2]
		}
	}
	name, org, hasOrg := strings.Cut(name, "#")
	idx, err := c.LoadIndex()
	if err != nil {
		return nil, nil, err
	}
	if hasOrg {
		for _, e := range idx.Accounts {
			if e.Email == name && e.Org == org && (provider == "" || e.Provider == provider) {
				return idx, e, nil
			}
		}
		return nil, nil, fmt.Errorf("no tracked account matches %q", target)
	}
	pick := func(match func(*IndexEntry) bool) (*IndexEntry, error) {
		var found []*IndexEntry
		for _, e := range idx.Accounts {
			if (provider == "" || e.Provider == provider) && match(e) {
				found = append(found, e)
			}
		}
		if len(found) > 1 {
			names := make([]string, len(found))
			for i, e := range found {
				names[i] = e.Label + " → " + e.Describe()
			}
			return nil, fmt.Errorf("%q matches %d accounts (%s) — use the label, or claude:/codex:/agy:", name, len(found), strings.Join(names, ", "))
		}
		if len(found) == 1 {
			return found[0], nil
		}
		return nil, nil
	}
	e, err := pick(func(e *IndexEntry) bool { return e.Email == name })
	if err == nil && e == nil {
		e, err = pick(func(e *IndexEntry) bool { return e.Label == name })
	}
	if err != nil {
		return nil, nil, err
	}
	if e == nil {
		return nil, nil, fmt.Errorf("no tracked account matches %q", target)
	}
	return idx, e, nil
}

// RemoveAccount forgets an account: its tokens, its index entry and its cached usage.
func (c *Config) RemoveAccount(target string, provider Provider) (*IndexEntry, error) {
	_, e, err := c.FindAccount(target, provider)
	if err != nil {
		return nil, err
	}
	key := storeKey(e.Provider, e.Email, e.Org)
	if e.Provider == Codex {
		if err := withFileLock(c.resetAccountLockPath(key), func() error {
			return c.withResetState(func(s *resetState) error {
				if a := s.Accounts[key]; a != nil {
					a.AutoEnabled = false
					a.AutoArmed = false
					a.AutoStatus = "disabled"
				}
				return nil
			})
		}); err != nil {
			return nil, err
		}
	}
	if !e.Provider.IsPassive() {
		if err := c.tokenDelete(key); err != nil {
			return nil, err
		}
	}
	if err := withFileLock(c.indexLockFile(), func() error {
		latest, err := c.LoadIndex()
		if err != nil {
			return err
		}
		kept := latest.Accounts[:0]
		for _, a := range latest.Accounts {
			if a.Provider == e.Provider && a.Email == e.Email && a.Org == e.Org {
				continue
			}
			kept = append(kept, a)
		}
		latest.Accounts = kept
		if e.Provider == Antigravity {
			addIgnoredAgy(latest, e.Email)
		}
		return c.saveIndex(latest)
	}); err != nil {
		return nil, err
	}
	c.cacheDelete(storeKey(e.Provider, e.Email, e.Org))
	if e.Provider == Antigravity {
		c.removeAgyProfileDir(e.AgyProfile)
		if c.AgyActiveEmail() == e.Email {
			c.cacheDelete(agyActiveKey)
		}
	}
	return e, nil
}

// DescribeLive says who each CLI is signed in as. verify may use the network for an
// unrecognised Claude Code token; Codex is always local.
func (c *Config) DescribeLive(ctx context.Context, verify bool) (map[Provider]*LiveMatch, error) {
	idx, err := c.LoadIndex()
	if err != nil {
		return nil, err
	}
	records, err := c.LoadRecords(idx)
	if err != nil {
		return nil, err
	}
	out := map[Provider]*LiveMatch{}
	if live := c.ReadClaudeCode(); live != nil {
		m := matchClaudeLive(c, live, records)
		if verify {
			m = c.resolveClaudeLive(ctx, live, records)
		}
		out[Claude] = &m
	}
	if live := c.ReadCodexAuth(); live != nil {
		id := live.identity()
		out[Codex] = &LiveMatch{Email: id.Email, Org: id.AccountID, Verified: id.Email != ""}
	}
	if email := c.AgyActiveEmail(); email != "" {
		out[Antigravity] = &LiveMatch{Email: email, Verified: true}
	}
	return out, nil
}

// SwitchResult reports what SwitchAccount did.
type SwitchResult struct {
	Entry             *IndexEntry        `json:"entry"`
	AlreadyActive     bool               `json:"alreadyActive"`
	UntrackedReplaced string             `json:"untrackedReplaced,omitempty"` // previous untracked login
	UpdatedGlobal     bool               `json:"updatedGlobal"`               // provider credentials/cache updated
	CodexDaemon       *CodexDaemonResult `json:"codexDaemon,omitempty"`
}

// SwitchAccount points Claude Code or Codex's saved login at a tracked account.
// Running Claude Code sessions re-read credentials; Codex processes retain their
// current account. A running shared Codex daemon is restarted after a change;
// standalone sessions must be restarted by the user.
func (c *Config) SwitchAccount(ctx context.Context, target string, provider Provider) (*SwitchResult, error) {
	idx, e, err := c.FindAccount(target, provider)
	if err != nil {
		return nil, err
	}
	records, err := c.LoadRecords(idx)
	if err != nil {
		return nil, err
	}
	// The entry names one account; a record matches it by address and organization.
	find := func(rs []*Record, e *IndexEntry) *Record {
		for _, r := range rs {
			if r.Provider == e.Provider && r.Email == e.Email && r.OrgUUID == e.Org && !r.Missing {
				return r
			}
		}
		return nil
	}
	tracked := func(rs []*Record, m LiveMatch, p Provider) bool {
		for _, r := range rs {
			if r.Provider == p && !r.Missing && m.Is(r) {
				return true
			}
		}
		return false
	}
	res := &SwitchResult{Entry: e}

	if e.Provider.IsPassive() {
		return nil, fmt.Errorf("%s is tracked read-only via %s statusLine and cannot be switched by aiu — use /logout in agy to switch accounts", e.Describe(), e.Provider.Client())
	}

	if e.Provider == Codex {
		// Serialize saving credentials and restarting across CLI/app switches.
		// writeCodexAuth holds its separate auth lock only during the file write.
		err := withFileLockContext(ctx, filepath.Join(c.CodexHome, ".aiu-switch.lock"), codexSwitchLockWait, func() error {
			live, m, synced := c.SyncCodex(records, true)
			rec := find(synced, e)
			if rec == nil {
				return fmt.Errorf("token for %s not found — sign in again for it", e.Describe())
			}
			if live != nil && m.Is(rec) && live.refreshToken() == rec.RefreshToken {
				res.AlreadyActive = true
				res.CodexDaemon = codexDaemonUnchanged()
				if c.codexRestartPending() {
					// An earlier switch saved this login but its restart never
					// finished; the daemon may still be draining.
					res.CodexDaemon = c.retryCodexRestart(ctx)
				}
				return nil
			}
			if live != nil && !tracked(synced, m, Codex) {
				res.UntrackedReplaced = firstNonEmpty(m.Email, "an unidentified account")
			}
			if rec, err = c.ensureFresh(ctx, rec, nil, nil, false); err != nil {
				return err
			}
			if _, err := c.writeCodexAuth(live, rec); err != nil {
				return err
			}
			res.UpdatedGlobal = true
			res.CodexDaemon = c.restartCodexDaemon(ctx)
			return nil
		})
		if err != nil {
			return nil, err
		}
		return res, nil
	}

	live, m, synced := c.SyncClaude(ctx, records, true)
	rec := find(synced, e)
	if rec != nil && m.Verified && m.Is(rec) {
		res.AlreadyActive = true
		return res, nil
	}
	if live != nil && !(m.Verified && tracked(synced, m, Claude)) {
		res.UntrackedReplaced = firstNonEmpty(m.Email, "an unidentified account")
	}
	if rec == nil {
		return nil, fmt.Errorf("token for %s not found — sign in again for it", e.Describe())
	}
	if rec.IsReadOnly() {
		return nil, fmt.Errorf("%s was added read-only and cannot run Claude Code — re-add it with a full login to switch to it", e.Describe())
	}
	if rec, err = c.ensureFresh(ctx, rec, nil, nil, false); err != nil {
		return nil, err
	}
	patch := claudeTokenPatch(rec)
	patch["scopes"] = rec.Scopes
	patch["subscriptionType"] = rec.SubscriptionType
	patch["rateLimitTier"] = rec.RateLimitTier
	if _, err := c.writeClaudeCode(live, patch, true); err != nil {
		return nil, err
	}
	profile := map[string]any{}
	for k, v := range rec.Profile {
		profile[k] = v
	}
	profile["emailAddress"] = rec.Email
	updated, err := c.updateClaudeGlobalAccount(profile)
	if err != nil {
		c.Warn("switched, but could not update .claude.json: " + err.Error())
	}
	res.UpdatedGlobal = updated
	return res, nil
}
