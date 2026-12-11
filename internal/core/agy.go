package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	agyUsageSource   = "antigravity-statusline"
	agyStaleAfter    = 12 * time.Hour
	agyHookSubcmd    = "hook agy"
	agyHookLockWait  = 100 * time.Millisecond
	agyWriteInterval = 15 * time.Second
	maxAgyScriptSize = 1 << 20
)

var (
	agyAiuIdentRe       = regexp.MustCompile(`(?i)(^|[^a-z0-9])aiu([^a-z0-9]|$)`)
	agySubprocessCallRe = regexp.MustCompile(`(?i)["'](?:[^"'\n]*[/\\])?aiu(?:\.exe)?["']\s*,\s*(?:\[\s*)?["']hook["']\s*,\s*(?:["']--provider(?:=(?:agy|antigravity)|["']\s*,\s*["'](?:agy|antigravity))|["'](?:--)?(?:agy|antigravity))["']`)
	agyForLoopRe        = regexp.MustCompile(`^\s*for\s+([A-Za-z_][A-Za-z0-9_]*)\s+in\s+(.+)$`)
	agyVarAssignRe      = regexp.MustCompile(`^\s*(?:(?:export|local|readonly|declare|typeset)(?:\s+-[A-Za-z]+)*\s+)?\$?([A-Za-z_][A-Za-z0-9_]*)\s*=\s*(.+)$`)
)

// AgyStatusLinePayload is the documented JSON payload Antigravity CLI pipes to a
// configured statusLine command on stdin (https://antigravity.google/docs/cli/statusline).
type AgyStatusLinePayload struct {
	Product  string                    `json:"product,omitempty"`
	Email    string                    `json:"email"`
	PlanTier string                    `json:"plan_tier,omitempty"`
	Quota    map[string]AgyQuotaBucket `json:"quota,omitempty"`
}

// AgyQuotaBucket is one entry in Antigravity CLI's statusLine quota map.
type AgyQuotaBucket struct {
	RemainingFraction *float64 `json:"remaining_fraction,omitempty"`
	RemainingAmount   *float64 `json:"remaining_amount,omitempty"`
	ResetTime         string   `json:"reset_time,omitempty"`
	ResetInSeconds    *float64 `json:"reset_in_seconds,omitempty"`
	Disabled          bool     `json:"disabled,omitempty"`
}

type agyUsageEnvelope struct {
	Source    string                    `json:"source"`
	PlanTier  string                    `json:"plan_tier,omitempty"`
	FetchedAt string                    `json:"fetched_at,omitempty"`
	Quota     map[string]AgyQuotaBucket `json:"quota"`
}

// AgyHookStatus describes the state of AIU's statusLine hook in Antigravity CLI's
// settings.json.
type AgyHookStatus struct {
	Configured        bool   `json:"configured"`
	AlreadyConfigured bool   `json:"alreadyConfigured,omitempty"`
	CustomExisting    bool   `json:"customExisting,omitempty"`
	SettingsPath      string `json:"settingsPath"`
	Command           string `json:"command"`
	ExistingCommand   string `json:"existingCommand,omitempty"`
}

func (c *Config) indexLockFile() string {
	return filepath.Join(c.Dir, "accounts.lock")
}

// IngestAgyStatusLine records a quota snapshot piped by Antigravity CLI's
// statusLine hook. It stores no credentials, never accesses the Keychain, and
// makes no network requests. An unauthenticated payload (empty email, e.g.
// GEMINI_API_KEY mode) is a silent no-op returning (nil, nil).
func (c *Config) IngestAgyStatusLine(data []byte, label string) (*SavedAccount, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, nil
	}
	var payload AgyStatusLinePayload
	if err := json.Unmarshal(trimmed, &payload); err != nil {
		return nil, fmt.Errorf("invalid Antigravity statusLine JSON: %w", err)
	}
	email := strings.TrimSpace(payload.Email)
	if email == "" {
		return nil, nil
	}
	planTier := strings.TrimSpace(payload.PlanTier)
	nowTime := c.now().UTC()
	nowMs := nowTime.UnixMilli()

	// Fast path: skip locking/rewriting accounts.json when the account is already
	// indexed with the same plan tier and no explicit label change was requested,
	// or when the user explicitly removed this email until they re-opt-in via `aiu add --agy`.
	saved, ignored, err := c.upsertPassiveAccount(Antigravity, email, label, planTier)
	if err != nil {
		return nil, err
	}
	if ignored {
		return nil, nil
	}

	key := storeKey(Antigravity, email, "")
	if !agyCacheNeedsWrite(c.readCache(), key, email, planTier, payload.Quota, nowMs) {
		return saved, nil
	}

	var usageRaw json.RawMessage
	if len(payload.Quota) > 0 {
		env := agyUsageEnvelope{
			Source:    agyUsageSource,
			PlanTier:  planTier,
			FetchedAt: nowTime.Format(time.RFC3339),
			Quota:     payload.Quota,
		}
		raw, err := json.Marshal(env)
		if err != nil {
			return nil, err
		}
		usageRaw = raw
	}

	if err := c.withCacheLockTimeout(agyHookLockWait, func(data cache) bool {
		if !agyCacheNeedsWrite(data, key, email, planTier, payload.Quota, nowMs) {
			return false
		}
		changed := false
		act := data[agyActiveKey]
		if act == nil || act.Email != email || nowMs-act.VerifiedAt >= agyWriteInterval.Milliseconds() {
			data[agyActiveKey] = &cacheEntry{Email: email, VerifiedAt: nowMs}
			changed = true
		}
		if len(usageRaw) > 0 {
			e := data[key]
			if e == nil {
				e = &cacheEntry{}
			}
			if !agyUsageEquivalent(e.Usage, planTier, payload.Quota) || nowMs-e.FetchedAt >= agyWriteInterval.Milliseconds() || e.LastError != "" {
				e.Usage = usageRaw
				e.FetchedAt = nowMs
				e.AttemptedAt = nowMs
				e.LastError = ""
				data[key] = e
				changed = true
			}
		}
		return changed
	}); err != nil {
		// Cache contention during frequent statusLine renders should not fail the hook.
		if !errors.Is(err, errLocked) {
			return nil, err
		}
	}
	return saved, nil
}

func agyCacheNeedsWrite(data cache, key, email, planTier string, quota map[string]AgyQuotaBucket, nowMs int64) bool {
	act := data[agyActiveKey]
	if act == nil || act.Email != email || nowMs-act.VerifiedAt >= agyWriteInterval.Milliseconds() {
		return true
	}
	if len(quota) > 0 {
		e := data[key]
		if e == nil || e.LastError != "" || nowMs-e.FetchedAt >= agyWriteInterval.Milliseconds() {
			return true
		}
		if !agyUsageEquivalent(e.Usage, planTier, quota) {
			return true
		}
	}
	return false
}

func agyUsageEquivalent(existingRaw json.RawMessage, planTier string, quota map[string]AgyQuotaBucket) bool {
	if len(existingRaw) == 0 {
		return false
	}
	var prev agyUsageEnvelope
	if err := json.Unmarshal(existingRaw, &prev); err != nil {
		return false
	}
	if prev.Source != agyUsageSource || prev.PlanTier != planTier || len(prev.Quota) != len(quota) {
		return false
	}
	for k, cur := range quota {
		prevB, ok := prev.Quota[k]
		if !ok {
			return false
		}
		if !floatPtrEqual(prevB.RemainingFraction, cur.RemainingFraction) ||
			!floatPtrEqual(prevB.RemainingAmount, cur.RemainingAmount) ||
			prevB.ResetTime != cur.ResetTime ||
			prevB.Disabled != cur.Disabled {
			return false
		}
	}
	return true
}

func floatPtrEqual(a, b *float64) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func addIgnoredAgy(idx *Index, email string) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return
	}
	for _, existing := range idx.IgnoredAgy {
		if strings.ToLower(strings.TrimSpace(existing)) == norm {
			return
		}
	}
	idx.IgnoredAgy = append(idx.IgnoredAgy, norm)
}

func isIgnoredAgy(idx *Index, email string) bool {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" {
		return false
	}
	for _, existing := range idx.IgnoredAgy {
		if strings.ToLower(strings.TrimSpace(existing)) == norm {
			return true
		}
	}
	return false
}

func removeIgnoredAgy(idx *Index, email string) {
	norm := strings.ToLower(strings.TrimSpace(email))
	if norm == "" || len(idx.IgnoredAgy) == 0 {
		return
	}
	kept := idx.IgnoredAgy[:0]
	for _, existing := range idx.IgnoredAgy {
		if strings.ToLower(strings.TrimSpace(existing)) == norm {
			continue
		}
		kept = append(kept, existing)
	}
	idx.IgnoredAgy = kept
}

func (c *Config) clearIgnoredAgy() error {
	return withFileLock(c.indexLockFile(), func() error {
		idx, err := c.LoadIndex()
		if err != nil {
			return err
		}
		if len(idx.IgnoredAgy) == 0 {
			return nil
		}
		idx.IgnoredAgy = nil
		return c.saveIndex(idx)
	})
}

func (c *Config) upsertPassiveAccount(provider Provider, email, label, planTier string) (*SavedAccount, bool, error) {
	// Fast unlocked check to avoid rewriting accounts.json on every 300ms heartbeat.
	if idx, err := c.LoadIndex(); err == nil {
		if provider == Antigravity && label == "" && isIgnoredAgy(idx, email) {
			return nil, true, nil
		}
		for _, e := range idx.Accounts {
			if e.Provider == provider && e.Email == email && e.Org == "" {
				if (label == "" || e.Label == label) && (planTier == "" || e.PlanType == planTier) {
					return &SavedAccount{
						Record: &Record{
							Provider: provider,
							Email:    e.Email,
							Label:    e.Label,
							PlanType: e.PlanType,
							Source:   "statusline",
						},
						IsNew: false,
					}, false, nil
				}
				break
			}
		}
	}

	var saved *SavedAccount
	var ignored bool
	err := withFileLockTimeout(c.indexLockFile(), agyHookLockWait, func() error {
		idx, err := c.LoadIndex()
		if err != nil {
			return err
		}
		if provider == Antigravity && label == "" && isIgnoredAgy(idx, email) {
			ignored = true
			return nil
		}
		var existing *IndexEntry
		for _, e := range idx.Accounts {
			if e.Provider == provider && e.Email == email && e.Org == "" {
				existing = e
				break
			}
		}
		effectiveLabel := label
		if effectiveLabel == "" && existing != nil {
			effectiveLabel = existing.Label
		}
		if effectiveLabel == "" {
			effectiveLabel = autoLabel(idx, provider, existing, email, "")
		}
		effectivePlan := firstNonEmpty(planTier, "")
		if existing != nil {
			if effectivePlan == "" {
				effectivePlan = existing.PlanType
			}
			existing.Label = effectiveLabel
			existing.PlanType = effectivePlan
		} else {
			idx.Accounts = append(idx.Accounts, &IndexEntry{
				Email:    email,
				Label:    effectiveLabel,
				Provider: provider,
				PlanType: effectivePlan,
				AddedAt:  c.now().UTC().Format(time.RFC3339),
			})
		}
		if err := c.saveIndex(idx); err != nil {
			return err
		}
		saved = &SavedAccount{
			Record: &Record{
				Provider: provider,
				Email:    email,
				Label:    effectiveLabel,
				PlanType: effectivePlan,
				Source:   "statusline",
			},
			IsNew: existing == nil,
		}
		return nil
	})
	if errors.Is(err, errLockTimeout) {
		return nil, false, nil
	}
	return saved, ignored, err
}

// AgyActiveEmail returns the email address most recently seen from Antigravity CLI's
// statusLine hook, or empty when no reading has been recorded yet.
func (c *Config) AgyActiveEmail() string {
	if e := c.readCache()[agyActiveKey]; e != nil {
		return e.Email
	}
	return ""
}

// AgyHookCommand builds the statusLine command string for aiu.
func AgyHookCommand(aiuBin string) string {
	bin := strings.TrimSpace(aiuBin)
	if bin == "" {
		bin = "aiu"
	}
	return shellQuoteCommand(bin) + " " + agyHookSubcmd
}

// AgyHookSnippet returns a shell snippet that captures stdin once and forwards it
// to both `aiu hook agy` and an existing custom statusLine renderer so stdin is
// never consumed before the user's script reads it.
func AgyHookSnippet(aiuBin, existingCmd string) string {
	cmd := AgyHookCommand(aiuBin)
	renderer := strings.TrimSpace(existingCmd)
	if renderer == "" {
		renderer = "<your-statusline-command>"
	}
	return "input=$(cat)\nprintf '%s' \"$input\" | " + cmd + " >/dev/null 2>&1 || true\nprintf '%s' \"$input\" | " + renderer
}

func shellQuoteCommand(s string) string {
	if s == "" {
		if runtime.GOOS == "windows" {
			return `""`
		}
		return "''"
	}
	safe := true
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '/' || r == '\\' || r == '.' || r == '_' || r == '-' || r == '~' || r == ':') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// isAiuAgyHookCommand reports whether cmd is a standalone AIU Antigravity hook
// invocation (e.g. `~/.local/bin/aiu hook agy`), rejecting shell pipelines,
// chained commands, or custom wrapper scripts that merely call `aiu hook agy`.
func isAiuAgyHookCommand(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" || strings.ContainsAny(trimmed, "|;&><$`\r\n()") {
		return false
	}
	args, ok := splitSimpleCommand(trimmed)
	if !ok || len(args) < 3 {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(args[0], `\`, "/")))
	if base != "aiu" && base != "aiu.exe" {
		return false
	}
	if args[1] != "hook" {
		return false
	}
	rest := args[2:]
	if len(rest) == 1 && (rest[0] == "agy" || rest[0] == "antigravity" || rest[0] == "--agy" || rest[0] == "--antigravity") {
		return true
	}
	return false
}

func splitSimpleCommand(s string) ([]string, bool) {
	var args []string
	var cur strings.Builder
	inArg := false
	var quote rune
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote = r
			inArg = true
		case r == ' ' || r == '\t':
			if inArg {
				args = append(args, cur.String())
				cur.Reset()
				inArg = false
			}
		default:
			cur.WriteRune(r)
			inArg = true
		}
	}
	if quote != 0 {
		return nil, false
	}
	if inArg {
		args = append(args, cur.String())
	}
	return args, true
}

type shellToken struct {
	value         string
	quoted        bool
	varExpandable bool
}

// customCommandInvokesAiuHook reports whether a non-standalone custom statusLine
// command already forwards stdin to `aiu hook agy`, either inline (e.g. a shell
// pipeline or wrapper) or inside the local script file it invokes.
func customCommandInvokesAiuHook(cmd string) bool {
	if shellTextInvokesAiuHook(cmd, false, 0) {
		return true
	}
	scriptPath := resolveStatusLineScriptPath(cmd)
	if scriptPath == "" {
		return false
	}
	info, err := os.Stat(scriptPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxAgyScriptSize {
		return false
	}
	data, err := os.ReadFile(scriptPath)
	if err != nil {
		return false
	}
	sampleLen := min(len(data), 8192)
	if bytes.IndexByte(data[:sampleLen], 0) >= 0 {
		return false
	}
	return shellTextInvokesAiuHook(string(data), true, 0)
}

func shellTextInvokesAiuHook(text string, allowSubprocessArrays bool, depth int) bool {
	if depth >= 3 {
		return false
	}
	aiuVars := map[string]bool{}
	var pending strings.Builder
	var cleanedDoc strings.Builder
	for _, rawLine := range strings.Split(text, "\n") {
		cleaned := stripScriptComment(strings.TrimSuffix(rawLine, "\r"))
		if strings.TrimSpace(cleaned) == "" {
			continue
		}
		if allowSubprocessArrays {
			if cleanedDoc.Len() > 0 {
				cleanedDoc.WriteByte('\n')
			}
			cleanedDoc.WriteString(cleaned)
		}
		if pending.Len() > 0 {
			pending.WriteByte(' ')
		}
		trimmedRight := strings.TrimRight(cleaned, " \t")
		if hasTrailingLineContinuation(trimmedRight) {
			pending.WriteString(trimmedRight[:len(trimmedRight)-1])
			continue
		}
		pending.WriteString(cleaned)
		stmt := pending.String()
		pending.Reset()
		if statementInvokesAiuHook(stmt, aiuVars, depth) {
			return true
		}
	}
	if pending.Len() > 0 {
		if statementInvokesAiuHook(pending.String(), aiuVars, depth) {
			return true
		}
	}
	if allowSubprocessArrays && cleanedDoc.Len() > 0 && agySubprocessCallRe.MatchString(cleanedDoc.String()) {
		return true
	}
	return false
}

func statementInvokesAiuHook(stmt string, aiuVars map[string]bool, depth int) bool {
	if m := agyForLoopRe.FindStringSubmatch(stmt); len(m) == 3 && agyAiuIdentRe.MatchString(m[2]) {
		aiuVars[m[1]] = true
	}
	if m := agyVarAssignRe.FindStringSubmatch(stmt); len(m) == 3 && agyAiuIdentRe.MatchString(m[2]) {
		aiuVars[m[1]] = true
	}
	for _, tokens := range extractShellCommands(stmt) {
		if code, isInline := extractInlineShellCode(tokens); isInline {
			if shellTextInvokesAiuHook(code, false, depth+1) {
				return true
			}
			continue
		}
		if commandTokensInvokeAiuHook(tokens, aiuVars) {
			return true
		}
	}
	return false
}

func hasTrailingLineContinuation(s string) bool {
	n := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		n++
	}
	return n%2 == 1
}

func stripScriptComment(line string) string {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") || strings.HasPrefix(trimmed, "::") {
		return ""
	}
	if len(trimmed) >= 3 && strings.EqualFold(trimmed[:3], "rem") && (len(trimmed) == 3 || trimmed[3] == ' ' || trimmed[3] == '\t') {
		return ""
	}
	var quote rune
	escaped := false
	for i := 0; i < len(line); i++ {
		c := line[i]
		if escaped {
			escaped = false
			continue
		}
		if quote != 0 {
			if c == '\\' && quote == '"' {
				escaped = true
			} else if rune(c) == quote {
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			escaped = true
		case '\'', '"':
			quote = rune(c)
		case '#':
			if i == 0 {
				return ""
			}
			switch line[i-1] {
			case ' ', '\t', ';', '|', '&', '(', ')':
				return line[:i]
			}
		}
	}
	return line
}

func extractShellCommands(s string) [][]shellToken {
	var cmds [][]shellToken
	var curCmd []shellToken
	var cur strings.Builder
	inTok := false
	quoted := false
	varExpandable := false

	flushToken := func() {
		if inTok {
			curCmd = append(curCmd, shellToken{
				value:         cur.String(),
				quoted:        quoted,
				varExpandable: varExpandable,
			})
			cur.Reset()
			inTok = false
			quoted = false
			varExpandable = false
		}
	}
	flushCmd := func() {
		flushToken()
		if len(curCmd) > 0 {
			cmds = append(cmds, curCmd)
			curCmd = nil
		}
	}

	var quote rune
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if quote == '"' {
			switch {
			case c == '\\' && i+1 < len(s):
				next := s[i+1]
				if next == '"' || next == '$' || next == '`' || next == '\\' {
					i++
					cur.WriteByte(next)
				} else {
					cur.WriteByte(c)
				}
			case c == '"':
				quote = 0
			case c == '$' && i+1 < len(s) && s[i+1] == '(':
				inner, end := scanBalancedParens(s, i+1)
				cmds = append(cmds, extractShellCommands(inner)...)
				i = end
			case c == '`':
				inner, end := scanBacktickSub(s, i)
				cmds = append(cmds, extractShellCommands(inner)...)
				i = end
			case c == '$':
				varExpandable = true
				cur.WriteByte(c)
			default:
				cur.WriteByte(c)
			}
			continue
		}

		// Unquoted context
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			flushToken()
		case c == '\\' && i+1 < len(s):
			inTok = true
			next := s[i+1]
			if strings.IndexByte(" \t;|&()<>$'\"`#\\", next) >= 0 {
				i++
				cur.WriteByte(next)
			} else {
				cur.WriteByte(c)
			}
		case c == '\'' || c == '"':
			inTok = true
			quoted = true
			quote = rune(c)
		case (c == '>' || c == '<') && i+1 < len(s) && s[i+1] == '(':
			flushToken()
			inner, end := scanBalancedParens(s, i+1)
			cmds = append(cmds, extractShellCommands(inner)...)
			i = end
		case c == '$' && i+1 < len(s) && s[i+1] == '(':
			inTok = true
			inner, end := scanBalancedParens(s, i+1)
			cmds = append(cmds, extractShellCommands(inner)...)
			i = end
		case c == '`':
			inTok = true
			inner, end := scanBacktickSub(s, i)
			cmds = append(cmds, extractShellCommands(inner)...)
			i = end
		case c == ';' || c == '(' || c == ')':
			flushCmd()
		case c == '|':
			if i+1 < len(s) && (s[i+1] == '|' || s[i+1] == '&') {
				i++
			}
			flushCmd()
		case c == '&':
			curStr := cur.String()
			if strings.HasSuffix(curStr, ">") || strings.HasSuffix(curStr, "<") {
				inTok = true
				cur.WriteByte(c)
			} else if curStr == "" && i+1 < len(s) && s[i+1] == '>' {
				inTok = true
				cur.WriteByte(c)
			} else {
				if i+1 < len(s) && s[i+1] == '&' {
					i++
				}
				flushCmd()
			}
		case c == '$':
			inTok = true
			varExpandable = true
			cur.WriteByte(c)
		default:
			inTok = true
			cur.WriteByte(c)
		}
	}
	flushCmd()
	return cmds
}

func scanBalancedParens(s string, openIdx int) (string, int) {
	depth := 0
	var quote rune
	for i := openIdx; i < len(s); i++ {
		c := s[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			}
			continue
		}
		if quote == '"' {
			if c == '\\' && i+1 < len(s) {
				i++
				continue
			}
			if c == '"' {
				quote = 0
			}
			continue
		}
		switch c {
		case '\\':
			if i+1 < len(s) {
				i++
			}
		case '\'', '"':
			quote = rune(c)
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[openIdx+1 : i], i
			}
		}
	}
	return s[openIdx+1:], len(s) - 1
}

func scanBacktickSub(s string, openIdx int) (string, int) {
	for i := openIdx + 1; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == '`' {
			return s[openIdx+1 : i], i
		}
	}
	return s[openIdx+1:], len(s) - 1
}

func skipLeadingCommandWrappers(tokens []shellToken) int {
	i := 0
	for i < len(tokens) {
		tok := tokens[i]
		if !tok.quoted && isRedirectionOperatorToken(tok.value) {
			i += 2
			continue
		}
		if !tok.quoted && hasRedirectionPrefix(tok.value) {
			i++
			continue
		}
		if !tok.quoted && isEnvAssignment(tok.value) {
			i++
			continue
		}
		base := commandBaseName(tok.value)
		switch {
		case base == "env":
			i++
			for i < len(tokens) && (strings.HasPrefix(tokens[i].value, "-") || (!tokens[i].quoted && isEnvAssignment(tokens[i].value))) {
				i++
			}
			continue
		case !tok.quoted && (base == "if" || base == "elif" || base == "then" || base == "else" ||
			base == "while" || base == "until" || base == "do" || base == "{" || base == "!"):
			i++
			continue
		case !tok.quoted && (base == "command" || base == "exec" || base == "nohup" || base == "nice" || base == "time"):
			i++
			for i < len(tokens) && strings.HasPrefix(tokens[i].value, "-") {
				i++
			}
			continue
		case !tok.quoted && tok.value == "&":
			i++
			continue
		}
		break
	}
	return i
}

func extractInlineShellCode(tokens []shellToken) (string, bool) {
	i := skipLeadingCommandWrappers(tokens)
	if i >= len(tokens) {
		return "", false
	}
	interp := commandBaseName(tokens[i].value)
	switch interp {
	case "sh", "bash", "zsh", "dash", "ksh", "fish", "pwsh", "powershell", "cmd":
	default:
		return "", false
	}
	i++
	for i < len(tokens) {
		arg := tokens[i].value
		if arg == "--" {
			return "", false
		}
		if isInlineCodeFlag(interp, arg) {
			if i+1 < len(tokens) {
				return tokens[i+1].value, true
			}
			return "", false
		}
		if strings.HasPrefix(arg, "-") || (interp == "cmd" && strings.HasPrefix(arg, "/")) {
			i++
			continue
		}
		return "", false
	}
	return "", false
}

func commandTokensInvokeAiuHook(tokens []shellToken, aiuVars map[string]bool) bool {
	i := skipLeadingCommandWrappers(tokens)
	if i >= len(tokens) {
		return false
	}
	cmdTok := tokens[i]
	isAiu := commandBaseName(cmdTok.value) == "aiu"
	if !isAiu && cmdTok.varExpandable {
		if varName := extractShellVarName(cmdTok.value); varName != "" && aiuVars[varName] {
			isAiu = true
		}
	}
	if !isAiu {
		return false
	}
	args := filterRedirectionTokens(tokens[i+1:])
	return isAgyHookInvocationArgs(args)
}

func extractShellVarName(s string) string {
	if !strings.HasPrefix(s, "$") {
		return ""
	}
	rest := s[1:]
	if strings.HasPrefix(rest, "{") && strings.HasSuffix(rest, "}") {
		rest = rest[1 : len(rest)-1]
	}
	if rest == "" {
		return ""
	}
	for i := 0; i < len(rest); i++ {
		c := rest[i]
		isValid := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9')
		if !isValid {
			return ""
		}
	}
	return rest
}

func isRedirectionOperatorToken(s string) bool {
	switch s {
	case ">", ">>", "<", "<<", "<<<", "<>", ">&", "<&", "1>", "1>>", "2>", "2>>", "&>", "&>>":
		return true
	default:
		return false
	}
}

func hasRedirectionPrefix(s string) bool {
	if strings.HasPrefix(s, ">") || strings.HasPrefix(s, "<") || strings.HasPrefix(s, "&>") {
		return true
	}
	if len(s) >= 2 && s[0] >= '0' && s[0] <= '9' && (s[1] == '>' || s[1] == '<') {
		return true
	}
	return false
}

func filterRedirectionTokens(tokens []shellToken) []string {
	var out []string
	for i := 0; i < len(tokens); i++ {
		tok := tokens[i]
		if !tok.quoted && isRedirectionOperatorToken(tok.value) {
			i++
			continue
		}
		if !tok.quoted && hasRedirectionPrefix(tok.value) {
			continue
		}
		out = append(out, tok.value)
	}
	return out
}

func isAgyHookInvocationArgs(args []string) bool {
	if len(args) < 2 || !strings.EqualFold(args[0], "hook") {
		return false
	}
	hasAgy := false
	for i := 1; i < len(args); i++ {
		arg := strings.ToLower(args[i])
		switch {
		case arg == "agy" || arg == "antigravity" || arg == "--agy" || arg == "--antigravity":
			hasAgy = true
		case arg == "--provider=agy" || arg == "--provider=antigravity":
			hasAgy = true
		case arg == "--provider":
			if i+1 >= len(args) {
				return false
			}
			val := strings.ToLower(args[i+1])
			if val != "agy" && val != "antigravity" {
				return false
			}
			hasAgy = true
			i++
		case strings.HasPrefix(arg, "--provider="):
			return false
		case arg == "--label" || arg == "-l":
			if i+1 >= len(args) {
				return false
			}
			i++
		case strings.HasPrefix(arg, "--label="):
		default:
			return false
		}
	}
	return hasAgy
}

func resolveStatusLineScriptPath(cmd string) string {
	args, ok := splitSimpleCommand(strings.TrimSpace(cmd))
	if !ok || len(args) == 0 {
		return ""
	}
	i := 0
	for i < len(args) && isEnvAssignment(args[i]) {
		i++
	}
	if i < len(args) && commandBaseName(args[i]) == "env" {
		i++
		for i < len(args) && (strings.HasPrefix(args[i], "-") || isEnvAssignment(args[i])) {
			i++
		}
	}
	if i >= len(args) {
		return ""
	}
	if interp := commandBaseName(args[i]); isScriptInterpreter(interp) {
		i++
		for i < len(args) {
			arg := args[i]
			if arg == "--" {
				i++
				break
			}
			if isInlineCodeFlag(interp, arg) {
				return ""
			}
			if strings.HasPrefix(arg, "-") || (interp == "cmd" && strings.HasPrefix(arg, "/")) {
				i++
				continue
			}
			break
		}
	}
	if i >= len(args) {
		return ""
	}
	return expandHomePath(args[i])
}

func commandBaseName(arg string) string {
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(arg, `\`, "/")))
	return strings.TrimSuffix(base, ".exe")
}

func isEnvAssignment(arg string) bool {
	eq := strings.IndexByte(arg, '=')
	if eq <= 0 {
		return false
	}
	for i := 0; i < eq; i++ {
		c := arg[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_') {
			return false
		}
	}
	return true
}

func isScriptInterpreter(name string) bool {
	switch name {
	case "sh", "bash", "zsh", "dash", "ksh", "fish",
		"python", "python3", "node", "ruby", "perl",
		"pwsh", "powershell", "cmd":
		return true
	default:
		return false
	}
}

func isInlineCodeFlag(interp, arg string) bool {
	lower := strings.ToLower(arg)
	switch interp {
	case "sh", "bash", "zsh", "dash", "ksh", "fish":
		if lower == "-c" {
			return true
		}
		if len(lower) > 2 && strings.HasPrefix(lower, "-") && !strings.HasPrefix(lower, "--") {
			hasC := false
			for _, c := range lower[1:] {
				if c < 'a' || c > 'z' {
					return false
				}
				if c == 'c' {
					hasC = true
				}
			}
			return hasC
		}
		return false
	case "python", "python3":
		return lower == "-c"
	case "pwsh", "powershell":
		return lower == "-c" || lower == "-command" || lower == "-encodedcommand" || lower == "-enc"
	case "cmd":
		return lower == "/c" || lower == "/k"
	case "node", "ruby", "perl":
		return lower == "-e" || lower == "-p" || lower == "--eval"
	default:
		return false
	}
}

func expandHomePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	switch {
	case p == "~":
		return home
	case strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`):
		return filepath.Join(home, p[2:])
	case strings.HasPrefix(p, "$HOME/"):
		return filepath.Join(home, p[len("$HOME/"):])
	case strings.HasPrefix(p, "${HOME}/"):
		return filepath.Join(home, p[len("${HOME}/"):])
	default:
		return p
	}
}

// AgyHookConfigured inspects Antigravity CLI's settings.json without modifying it.
func (c *Config) AgyHookConfigured() *AgyHookStatus {
	st := &AgyHookStatus{SettingsPath: c.AgySettingsFile}
	if c.AgySettingsFile == "" {
		return st
	}
	var doc map[string]json.RawMessage
	if ok, err := readJSONFile(c.AgySettingsFile, &doc); !ok || err != nil {
		return st
	}
	var sl map[string]any
	if json.Unmarshal(doc["statusLine"], &sl) != nil || sl == nil {
		return st
	}
	cmd := strings.TrimSpace(str(sl["command"]))
	if cmd == "" {
		return st
	}
	st.ExistingCommand = cmd
	enabled := true
	if b, ok := sl["enabled"].(bool); ok {
		enabled = b
	}
	if isAiuAgyHookCommand(cmd) {
		st.Configured = enabled
		st.Command = cmd
	} else {
		st.CustomExisting = true
		if customCommandInvokesAiuHook(cmd) {
			st.Configured = enabled
			st.Command = cmd
		}
	}
	return st
}

// SetupAgyStatusLine configures Antigravity CLI's official statusLine hook in
// ~/.gemini/antigravity-cli/settings.json with stack_with_default=true so the
// built-in status line stays intact. If the user already has a custom non-AIU
// statusLine command, it is left untouched and CustomExisting is reported; when
// that custom command or script already forwards to `aiu hook agy`, Configured
// and AlreadyConfigured are also reported and ignored accounts are cleared.
func (c *Config) SetupAgyStatusLine(aiuBin string) (*AgyHookStatus, error) {
	if c.AgySettingsFile == "" {
		return nil, errors.New("Antigravity CLI settings path is not configured")
	}
	hookCmd := AgyHookCommand(aiuBin)
	doc := map[string]json.RawMessage{}
	data, err := os.ReadFile(c.AgySettingsFile)
	if err == nil {
		if len(bytes.TrimSpace(data)) > 0 {
			if err := json.Unmarshal(data, &doc); err != nil {
				return nil, fmt.Errorf("cannot parse %s: %w", c.AgySettingsFile, err)
			}
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}

	var sl map[string]any
	if raw, ok := doc["statusLine"]; ok && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &sl); err != nil {
			sl = nil
		}
	}
	if sl != nil {
		existing := strings.TrimSpace(str(sl["command"]))
		enabled := true
		if b, ok := sl["enabled"].(bool); ok {
			enabled = b
		}
		if existing != "" && !isAiuAgyHookCommand(existing) {
			if enabled && customCommandInvokesAiuHook(existing) {
				// Re-running `aiu add --agy` explicitly opts back in for previously removed accounts.
				if err := c.clearIgnoredAgy(); err != nil {
					return nil, err
				}
				return &AgyHookStatus{
					Configured:        true,
					AlreadyConfigured: true,
					CustomExisting:    true,
					SettingsPath:      c.AgySettingsFile,
					Command:           existing,
					ExistingCommand:   existing,
				}, nil
			}
			return &AgyHookStatus{
				Configured:      false,
				CustomExisting:  true,
				SettingsPath:    c.AgySettingsFile,
				Command:         hookCmd,
				ExistingCommand: existing,
			}, nil
		}
		stacked, _ := sl["stack_with_default"].(bool)
		if existing == hookCmd && enabled && stacked {
			// Re-running `aiu add --agy` explicitly opts back in for previously removed accounts.
			if err := c.clearIgnoredAgy(); err != nil {
				return nil, err
			}
			return &AgyHookStatus{
				Configured:        true,
				AlreadyConfigured: true,
				SettingsPath:      c.AgySettingsFile,
				Command:           hookCmd,
				ExistingCommand:   existing,
			}, nil
		}
	} else {
		sl = map[string]any{}
	}

	sl["type"] = "command"
	sl["command"] = hookCmd
	sl["stack_with_default"] = true
	if b, ok := sl["enabled"].(bool); ok && !b {
		sl["enabled"] = true
	}
	slRaw, err := json.Marshal(sl)
	if err != nil {
		return nil, err
	}
	doc["statusLine"] = slRaw
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := writeAtomicFile(c.AgySettingsFile, append(out, '\n'), false, true); err != nil {
		return nil, err
	}
	if err := c.clearIgnoredAgy(); err != nil {
		return nil, err
	}
	return &AgyHookStatus{
		Configured:   true,
		SettingsPath: c.AgySettingsFile,
		Command:      hookCmd,
	}, nil
}

// agyHasRolledOver reports whether any quota bucket in raw had a reset_time in the past.
func agyHasRolledOver(raw json.RawMessage, now time.Time) bool {
	var body map[string]any
	if json.Unmarshal(raw, &body) != nil {
		return false
	}
	quota := obj(body["quota"])
	if len(quota) == 0 {
		return false
	}
	fetchedAt, _ := time.Parse(time.RFC3339Nano, str(body["fetched_at"]))
	for _, v := range quota {
		b := obj(v)
		if b == nil {
			continue
		}
		if _, hasFrac := num(b["remaining_fraction"]); !hasFrac {
			continue
		}
		if at, ok := agyBucketResetTime(b, fetchedAt); ok && !at.After(now) {
			return true
		}
	}
	return false
}

func agyBucketResetTime(b map[string]any, fetchedAt time.Time) (time.Time, bool) {
	if s := str(b["reset_time"]); s != "" {
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC(), true
		}
	}
	if secs, ok := num(b["reset_in_seconds"]); ok && secs > 0 && !fetchedAt.IsZero() {
		return fetchedAt.UTC().Add(time.Duration(secs * float64(time.Second))), true
	}
	return time.Time{}, false
}
