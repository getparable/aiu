package core

import (
	"fmt"
	"time"
)

// Record is one account's stored login. Times are Unix milliseconds, matching what
// Claude Code writes, so values copy across without conversion.
type Record struct {
	Provider              Provider       `json:"provider"`
	Email                 string         `json:"email"`
	Label                 string         `json:"label,omitempty"`
	AccessToken           string         `json:"accessToken,omitempty"`
	RefreshToken          string         `json:"refreshToken,omitempty"`
	IDToken               string         `json:"idToken,omitempty"`
	ExpiresAt             int64          `json:"expiresAt,omitempty"`
	RefreshTokenExpiresAt int64          `json:"refreshTokenExpiresAt,omitempty"`
	LastRefresh           int64          `json:"lastRefresh,omitempty"`
	Scopes                []string       `json:"scopes,omitempty"`
	SubscriptionType      string         `json:"subscriptionType,omitempty"`
	RateLimitTier         string         `json:"rateLimitTier,omitempty"`
	PlanType              string         `json:"planType,omitempty"`
	AgyProfile            string         `json:"agyProfile,omitempty"`
	AgyHome               string         `json:"agyHome,omitempty"`
	AccountID             string         `json:"accountId,omitempty"`
	UserID                string         `json:"userId,omitempty"`
	OrgUUID               string         `json:"orgUuid,omitempty"`
	OrgName               string         `json:"orgName,omitempty"`
	Profile               map[string]any `json:"profile,omitempty"`
	Source                string         `json:"source,omitempty"`
	CapturedAt            int64          `json:"capturedAt,omitempty"`
	UpdatedAt             int64          `json:"updatedAt,omitempty"`

	// Missing marks an index entry whose tokens are gone from the store.
	Missing bool `json:"-"`
}

// StoreKey is the name a record is stored and cached under. One address can hold
// both subscriptions, and — on Claude — several organizations with separate limits,
// so the provider and the organization are both part of the key.
func (r *Record) StoreKey() string { return storeKey(r.Provider, r.Email, r.OrgUUID) }

func storeKey(p Provider, email, org string) string {
	key := string(p) + ":" + email
	if org != "" {
		key += "#" + org
	}
	return key
}

// IsExpired reports whether the access token is within margin of expiry.
func (r *Record) IsExpired(now time.Time, margin time.Duration) bool {
	return r.ExpiresAt == 0 || r.ExpiresAt-now.UnixMilli() <= margin.Milliseconds()
}

// IsReadOnly is a login minted with only user:profile (Claude) or a passively
// tracked provider (Antigravity): it reads usage but cannot be switched to.
func (r *Record) IsReadOnly() bool {
	if r.Provider.IsPassive() {
		return true
	}
	if r.Provider != Claude || len(r.Scopes) == 0 {
		return false
	}
	for _, s := range r.Scopes {
		if s == "user:inference" {
			return false
		}
	}
	return true
}

// IndexEntry is one tracked account; tokens live in the store, not here.
type IndexEntry struct {
	Email string `json:"email"`
	Label string `json:"label"`
	// Org is the Claude organization uuid, or the ChatGPT account id: the same
	// address can hold two of either, each with its own limits.
	Org      string   `json:"org,omitempty"`
	OrgName  string   `json:"orgName,omitempty"`
	Provider   Provider `json:"provider"`
	PlanType   string   `json:"planType,omitempty"`   // non-secret plan tier for passive providers
	AgyProfile string   `json:"agyProfile,omitempty"` // isolated HOME dir name under <Dir>/agy-profiles/
	AgyHome    string   `json:"agyHome,omitempty"`    // recorded HOME directory for passive statusLine readings
	AddedAt    string   `json:"addedAt,omitempty"`
}

// Describe names an account for an error message.
func (e *IndexEntry) Describe() string {
	if e.OrgName != "" {
		return string(e.Provider) + ":" + e.Email + " (" + e.OrgName + ")"
	}
	return string(e.Provider) + ":" + e.Email
}

// Index is the account list, in the order accounts were added.
type Index struct {
	Version    int           `json:"version"`
	Accounts   []*IndexEntry `json:"accounts"`
	IgnoredAgy []string      `json:"ignoredAgy,omitempty"` // Antigravity emails explicitly removed by the user
	// AgyForwarder attests a custom Antigravity statusLine command proven to
	// forward to `aiu hook agy` (see agy_probe.go).
	AgyForwarder *AgyForwarder `json:"agyForwarder,omitempty"`
}

// LoadIndex reads the account list; no file is an empty list.
func (c *Config) LoadIndex() (*Index, error) {
	idx := &Index{Version: 1}
	ok, err := readJSONFile(c.indexFile(), idx)
	if err != nil {
		return nil, fmt.Errorf("account index is unreadable (%v) — move it aside and re-add accounts; stored tokens are untouched", err)
	}
	if !ok || idx.Accounts == nil {
		idx.Accounts = []*IndexEntry{}
	}
	c.fillMissingOrgs(idx)
	return idx, nil
}

// fillMissingOrgs upgrades accounts stored before keys carried an organization. Until
// an entry knows its organization, a second organization on the same address would
// look like the same account and overwrite it. Best effort: a failure here leaves the
// account exactly as it was.
func (c *Config) fillMissingOrgs(idx *Index) {
	changed := false
	for _, e := range idx.Accounts {
		if e.Org != "" || e.Provider.IsPassive() {
			continue
		}
		oldKey := storeKey(e.Provider, e.Email, "")
		r, err := c.tokenGet(oldKey)
		if err != nil || r == nil {
			continue
		}
		org, orgName := r.AccountID, ""
		if e.Provider == Claude {
			org, orgName = str(r.Profile["organizationUuid"]), str(r.Profile["organizationName"])
		}
		if org == "" {
			continue
		}
		r.OrgUUID, r.OrgName = org, orgName
		if err := c.tokenRekey(oldKey, storeKey(e.Provider, e.Email, org), r); err != nil {
			c.Warn("could not re-key " + e.Email + ": " + err.Error())
			continue
		}
		e.Org, e.OrgName, changed = org, orgName, true
	}
	if changed {
		if err := c.saveIndex(idx); err != nil {
			c.Warn("could not save the account index: " + err.Error())
		}
	}
}

func (c *Config) saveIndex(idx *Index) error { return writePrivateJSON(c.indexFile(), idx) }

func (c *Config) tokenRekey(oldKey, newKey string, record *Record) error {
	if c.UseKeychain {
		return c.rekeyKeychainToken(oldKey, newKey, record)
	}
	if err := c.tokenSet(newKey, record); err != nil {
		return err
	}
	return c.tokenDelete(oldKey)
}

func (c *Config) tokenGet(key string) (*Record, error) {
	if c.UseKeychain {
		vault, err := c.loadKeychainVault()
		if err != nil {
			return nil, err
		}
		return vault.record(key), nil
	}
	store := map[string]*Record{}
	if _, err := readTokenStore(c, &store); err != nil {
		return nil, err
	}
	return store[key], nil
}

func (c *Config) tokenSet(key string, r *Record) error {
	if c.UseKeychain {
		return c.updateKeychainVault(func(vault *keychainVault) {
			key = vault.canonicalKey(key)
			delete(vault.DeletedRecords, key)
			vault.Records[key] = r
		})
	}
	return withFileLock(c.fileStore()+".lock", func() error {
		store := map[string]*Record{}
		if _, err := readTokenStore(c, &store); err != nil {
			return err
		}
		store[key] = r
		return writeTokenStore(c, store)
	})
}

func (c *Config) tokenDelete(key string) error {
	if c.UseKeychain {
		return c.deleteKeychainToken(key)
	}
	return withFileLock(c.fileStore()+".lock", func() error {
		store := map[string]*Record{}
		if _, err := readTokenStore(c, &store); err != nil {
			return err
		}
		delete(store, key)
		return writeTokenStore(c, store)
	})
}

// LoadRecords joins the index with the stored tokens. Passive providers (such as
// Antigravity) store no tokens and never touch the Keychain or token file.
func (c *Config) LoadRecords(idx *Index) ([]*Record, error) {
	hasTokenAccounts := false
	for _, e := range idx.Accounts {
		if !e.Provider.IsPassive() {
			hasTokenAccounts = true
			break
		}
	}
	var vault *keychainVault
	if c.UseKeychain && hasTokenAccounts {
		var err error
		vault, err = c.loadKeychainVault()
		if err != nil {
			return nil, err
		}
	}
	out := make([]*Record, 0, len(idx.Accounts))
	for _, e := range idx.Accounts {
		if e.Provider.IsPassive() {
			source := "statusline"
			agyHome := e.AgyHome
			if e.AgyProfile != "" {
				source = "agy-profile"
				if dir, err := c.agyProfileDir(e.AgyProfile); err == nil {
					agyHome = dir
				}
			}
			out = append(out, &Record{
				Provider:   e.Provider,
				Email:      e.Email,
				Label:      e.Label,
				OrgUUID:    e.Org,
				OrgName:    e.OrgName,
				PlanType:   e.PlanType,
				AgyProfile: e.AgyProfile,
				AgyHome:    agyHome,
				Source:     source,
			})
			continue
		}
		key := storeKey(e.Provider, e.Email, e.Org)
		var r *Record
		if vault != nil {
			r = vault.record(key)
		} else {
			var err error
			r, err = c.tokenGet(key)
			if err != nil {
				return nil, err
			}
		}
		if r == nil {
			r = &Record{Missing: true}
		}
		r.Provider, r.Email, r.Label = e.Provider, e.Email, e.Label
		r.OrgUUID, r.OrgName = e.Org, e.OrgName
		out = append(out, r)
	}
	return out, nil
}
