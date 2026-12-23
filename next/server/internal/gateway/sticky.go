package gateway

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
	"github.com/tidwall/gjson"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/snapshot"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store/model"
)

// Rule sources: the core's defaults of the built-in platforms and the
// administrator's rules. Plugins take no part in sticky sessions
// (CONTRACTS §5.6).
const (
	sourceBuiltin = "builtin"
	sourceAdmin   = "admin"

	onFailureFailover = "failover"
	onFailureStick    = "stick"

	rulesTTL = 30 * time.Second
	// stickyRedisTimeout bounds calls made outside the request's context,
	// which may have ended. Reading a binding is not one of them: given up
	// on early, its session would move to another account.
	stickyRedisTimeout   = 200 * time.Millisecond
	maxStickyValueBytes  = 4 << 10
	stickyStatsKeyPrefix = "sticky:stats:"
)

var defaultKeyIncludes = []string{"group", "model", "rule"}

// sourceRank orders rule sources for same-name shadowing.
func sourceRank(source string) int {
	if source == sourceAdmin {
		return 2
	}
	return 1
}

// stickyRule is one sticky_rules row.
type stickyRule struct {
	ID          int64
	Name        string
	Source      string
	Enabled     bool
	Priority    int
	Match       manifest.StickyMatch
	KeySources  []manifest.StickyKeySource
	ValueRegex  string
	TTLSeconds  int
	KeyIncludes []string
	OnFailure   string
	PassHeaders []string // client headers forwarded upstream (CONTRACTS §81 rules)
	Customized  bool     // a built-in rule whose definition an administrator edited
	UpdatedBy   *int64
	UpdatedAt   time.Time

	re *regexp.Regexp
}

func (r *stickyRule) matches(protocol, model, userAgent string) bool {
	m := r.Match
	if !matchList(m.Protocols, protocol) || !anyGlob(m.Models, model) {
		return false
	}
	if len(m.UserAgentContains) == 0 {
		return true
	}
	ua := strings.ToLower(userAgent)
	for _, s := range m.UserAgentContains {
		if s != "" && strings.Contains(ua, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

func (r *stickyRule) includes(dim string) bool {
	inc := r.KeyIncludes
	if len(inc) == 0 {
		inc = defaultKeyIncludes
	}
	for _, d := range inc {
		if d == dim {
			return true
		}
	}
	return false
}

var unsafeKeyChars = regexp.MustCompile(`[^A-Za-z0-9_.\-]`)

// keySegment makes a rule name safe inside Redis keys and SCAN patterns.
func keySegment(name string) string {
	s := unsafeKeyChars.ReplaceAllString(name, "_")
	if s == "stats" {
		s = "stats_"
	}
	return s
}

func stickyStatsKey(rule string) string { return stickyStatsKeyPrefix + keySegment(rule) }

func stickyBindingPattern(rule string) string { return "sticky:" + keySegment(rule) + ":*" }

// stickyKey is sticky:{rule}:{group}:{model}:{sha256(value)}; dimensions not
// listed in keyIncludes are replaced by "_".
func stickyKey(r *stickyRule, groupID int64, model, value string) string {
	rule, group, mdl := "_", "_", "_"
	if r.includes("rule") {
		rule = keySegment(r.Name)
	}
	if r.includes("group") {
		group = itoa(groupID)
	}
	if r.includes("model") && model != "" {
		mdl = model
	}
	sum := sha256.Sum256([]byte(value))
	return "sticky:" + rule + ":" + group + ":" + mdl + ":" + hex.EncodeToString(sum[:])
}

// stickyKeyServes reports whether a binding key of stickyKey's shape could
// route a request of the group and model. The stats hashes (sticky:stats:
// {rule}) have too few segments to match.
func stickyKeyServes(key, group, model string) bool {
	rest, ok := strings.CutPrefix(key, "sticky:")
	if !ok {
		return false
	}
	// The rule segment never contains ':' (keySegment) and the hash is the
	// last segment; the model in between may contain ':'.
	_, rest, ok = strings.Cut(rest, ":")
	if !ok {
		return false
	}
	g, rest, ok := strings.Cut(rest, ":")
	if !ok {
		return false
	}
	end := strings.LastIndexByte(rest, ':')
	if end < 0 {
		return false
	}
	m := rest[:end]
	return (g == group || g == "_") && (m == model || m == "_")
}

// stickyScanCount is the SCAN batch over binding keys.
const stickyScanCount = 500

// scanStickyKeys calls fn with each SCAN batch of the keys matching pattern.
func scanStickyKeys(ctx context.Context, rdb redis.UniversalClient, pattern string, fn func([]string) error) error {
	var cursor uint64
	for {
		keys, next, err := rdb.Scan(ctx, cursor, pattern, stickyScanCount).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := fn(keys); err != nil {
				return err
			}
		}
		if next == 0 {
			return nil
		}
		cursor = next
	}
}

// ---------------------------------------------------------------- rule cache

// ruleCache holds the enabled rules (snapshot.Value: refreshed in the
// background past rulesTTL; config:changed invalidates it). Before any load
// succeeded a failed one serves no rules, and the database is asked again
// after snapshot.ErrorTTL.
type ruleCache struct {
	rules *snapshot.Value[[]*stickyRule]
	mu    sync.Mutex
	// override replaces the DB in tests.
	override []*stickyRule
}

func newRuleCache(db *store.DB) *ruleCache {
	return &ruleCache{rules: snapshot.New("sticky rules", rulesTTL, func(ctx context.Context) ([]*stickyRule, error) {
		if db == nil {
			return nil, nil
		}
		all, err := listRules(ctx, db.Gorm)
		if err != nil {
			return nil, err
		}
		return activeRules(all), nil
	})}
}

func (c *ruleCache) invalidate() { c.rules.Invalidate() }

// get returns the enabled rules in evaluation order. A built-in rule is
// shadowed by an admin rule with the same name.
func (c *ruleCache) get(ctx context.Context) []*stickyRule {
	c.mu.Lock()
	l := c.override
	c.mu.Unlock()
	if l != nil {
		return l
	}
	list, _ := c.rules.Get(ctx)
	return list
}

func activeRules(all []*stickyRule) []*stickyRule {
	// Among rules with the same name only the highest ranked source is
	// active: admin, then built-in.
	best := map[string]int{}
	for _, r := range all {
		if rk := sourceRank(r.Source); rk > best[r.Name] {
			best[r.Name] = rk
		}
	}
	list := make([]*stickyRule, 0, len(all))
	for _, r := range all {
		if !r.Enabled || sourceRank(r.Source) < best[r.Name] {
			continue
		}
		if r.ValueRegex != "" {
			re, err := regexp.Compile(r.ValueRegex)
			if err != nil {
				slog.Warn("gateway: sticky rule with invalid regex skipped", "rule", r.Name, "err", err)
				continue
			}
			r.re = re
		}
		list = append(list, r)
	}
	return list
}

const ruleColumns = `id, name, source, enabled, priority, match, key_sources,
	value_regex, ttl_seconds, key_includes, on_failure, updated_by, updated_at, customized, pass_headers`

func scanRule(row interface{ Scan(...any) error }) (*stickyRule, error) {
	var r stickyRule
	var match, sources, includes []byte
	if err := row.Scan(&r.ID, &r.Name, &r.Source, &r.Enabled, &r.Priority, &match, &sources,
		&r.ValueRegex, &r.TTLSeconds, &includes, &r.OnFailure, &r.UpdatedBy, &r.UpdatedAt, &r.Customized, (*store.Strings)(&r.PassHeaders)); err != nil {
		return nil, err
	}
	r.decodeDocuments(match, sources, includes)
	return &r, nil
}

// decodeDocuments reads the jsonb columns of the rule's row; a malformed
// document reads as empty rather than failing the rule list.
func (r *stickyRule) decodeDocuments(match, sources, includes []byte) {
	if len(match) > 0 {
		_ = json.Unmarshal(match, &r.Match)
	}
	if len(sources) > 0 {
		_ = json.Unmarshal(sources, &r.KeySources)
	}
	if len(includes) > 0 {
		_ = json.Unmarshal(includes, &r.KeyIncludes)
	}
}

// listRules reads every rule in rank order. The rules cache reloads it on
// the request path: the columns scanned row by row (scanRule).
func listRules(ctx context.Context, q *gorm.DB) ([]*stickyRule, error) {
	return store.CollectRows(store.G(ctx, q).Model(&model.StickyRule{}).Select(ruleColumns).Order("priority, id"),
		func(rows *sql.Rows) (*stickyRule, error) { return scanRule(rows) })
}

// ---------------------------------------------------------------- per-request state

// stickySession is the sticky state of one request.
type stickySession struct {
	rule         *stickyRule
	key          string
	ttl          time.Duration
	bound        int64 // account id bound before this request, 0 = none
	tried        bool  // the bound account was considered
	refused      bool  // the bound account has no room and the session does not leave it
	hit          int64 // the bound account while the request is on it, 0 = not
	keep         bool  // keep bindings of disabled accounts
	claimed      int64 // the account this request bound the session to
	released     bool  // this request took the session off a failing account
	initialBound int64
}

// resolveSticky finds the first enabled rule that matches the request and
// yields a session value, and reads its binding. A failed read is left in
// failureState.stickyErr (stickyUnavailable): the session may well be bound,
// so it is not a new one.
func (c *call) resolveSticky(ctx context.Context) *stickySession {
	g := c.g
	if !c.stickyCfg.Enabled || c.tokenCounting() {
		return nil
	}
	if g.d.Redis == nil {
		if c.failurePolicy != nil {
			c.failureState.stickyErr = errors.New("sticky store unavailable")
		}
		return nil
	}
	r, key := c.stickyMatch(ctx)
	if r == nil {
		return nil
	}
	ttl := r.TTLSeconds
	if ttl <= 0 {
		ttl = c.stickyCfg.DefaultTTLSeconds
	}
	s := &stickySession{rule: r, key: key, ttl: time.Duration(ttl) * time.Second, keep: c.stickyCfg.KeepOnAccountDisabled}
	raw, err := g.d.Redis.Get(ctx, s.key).Result()
	switch {
	case err == nil:
		s.bound = bindingAccount(raw)
		s.initialBound = s.bound
	case !errors.Is(err, redis.Nil):
		c.failureState.stickyErr = err
	}
	return s
}

// stickyUnavailable answers a request whose binding could not be read. ctx is
// the read's: a client that leaves fails the read too, with whatever error it
// ended in, and that is no fault of the store.
func stickyUnavailable(ctx context.Context) *gwError {
	if ctx.Err() != nil {
		return canceledErr()
	}
	return fromCore(core.ErrUnavailable.WithMessage("sticky store unavailable"), errTypeInternal)
}

// stickyMatched is a stickyMatch answer and the model and body it was
// derived from.
type stickyMatched struct {
	rule        *stickyRule
	key         string
	value       string // the session value, as the rule took it
	model       string
	bodyVersion uint64
}

// stickyMatch returns the first rule that matches the request and yields a
// session value, with the binding key it derives; nil when none does. The
// answer is kept while the model and body stay the same, so the fingerprint
// (before the hooks) and resolveSticky (after them) usually derive it once.
func (c *call) stickyMatch(ctx context.Context) (*stickyRule, string) {
	if m := c.matched; m != nil && m.model == c.model && m.bodyVersion == c.bodyVersion {
		return m.rule, m.key
	}
	c.matched = &stickyMatched{model: c.model, bodyVersion: c.bodyVersion}
	ua := c.c.Request.UserAgent()
	for _, r := range c.g.rules.get(ctx) {
		if !r.matches(c.ep.Protocol, c.model, ua) {
			continue
		}
		if v := c.stickyValue(ctx, r); v != "" {
			c.matched.rule, c.matched.key, c.matched.value = r, stickyKey(r, c.principal.Group.ID, c.model, v), v
			break
		}
	}
	return c.matched.rule, c.matched.key
}

// sessionValue is the session value the request's sticky rule took, as
// it was taken: a conversion makes it the request's cache key unless the
// client gave one (convert.Options.SessionKey). Empty when sticky sessions
// are off or no rule yields a value, so the cache key and the account
// affinity always come from the same rule.
func (c *call) sessionValue(ctx context.Context) string {
	if !c.stickyCfg.Enabled {
		return ""
	}
	c.stickyMatch(ctx)
	return c.matched.value
}

// sessionFingerprint is RequestMeta.session_fingerprint: the HMAC-SHA-256 of
// the request's sticky key under the installation's fingerprintKey, so
// plugins can tell sessions apart without seeing, or being able to confirm a
// guess of, the client's session value. Empty when no rule yields a session
// value.
func (c *call) sessionFingerprint(ctx context.Context) string {
	_, key := c.stickyMatch(ctx)
	if key == "" {
		return ""
	}
	mac := hmac.New(sha256.New, c.g.fingerprintKey)
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))
}

func (c *call) stickyValue(ctx context.Context, r *stickyRule) string {
	for _, src := range r.KeySources {
		var v string
		switch src.Type {
		case "body":
			res := gjson.GetBytes(c.body, src.Path)
			switch {
			case res.Type == gjson.String:
				v = res.String()
			case res.Exists() && res.Type != gjson.Null:
				v = res.Raw
			}
		case "header":
			v = c.c.GetHeader(src.Name)
		case "api_key":
			v = itoa(c.principal.KeyID)
		case "user":
			v = itoa(c.principal.UserID)
		}
		v = strings.TrimSpace(v)
		if v != "" && r.re != nil {
			m := r.re.FindStringSubmatch(v)
			switch {
			case m == nil:
				v = ""
			case len(m) > 1 && m[1] != "":
				v = m[1]
			default:
				v = m[0]
			}
		}
		if v != "" {
			return truncateUTF8(v, maxStickyValueBytes)
		}
	}
	return ""
}

// stickyDeleteIfValue deletes a binding only while it still holds the value
// that was read, so a session rebound meanwhile keeps its new binding.
const stickyDeleteIfValue = `if (redis.call('GET',KEYS[1]) or '') == ARGV[1] then return redis.call('DEL',KEYS[1]) end return 0`

// dropBinding deletes the session binding unless bindings of disabled
// accounts are kept.
func (c *call) dropBinding(ctx context.Context, s *stickySession) {
	if s == nil || s.keep || c.g.d.Redis == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stickyRedisTimeout)
	defer cancel()
	if _, err := c.g.d.Redis.Eval(rctx, stickyRelease, []string{s.key}, strconv.FormatInt(s.bound, 10)).Result(); err != nil {
		slog.WarnContext(ctx, "gateway: drop sticky binding", "err", err)
	}
	s.bound = 0
}

// stickyAttempt says an attempt on account id is the binding's. One elsewhere
// ends the hit.
func (c *call) stickyAttempt(id int64) bool {
	s := c.sticky
	if s == nil {
		return false
	}
	if s.hit != id {
		s.hit = 0
	}
	return s.hit == id
}

// stampSticky writes the matched rule and whether this attempt went to the
// bound account into the usage record. A plugin that executes the request
// commits usage inside the attempt, before finishSticky runs, so the attempt
// stamps the record before it is cloned for the commit.
func (c *call) stampSticky() {
	if s := c.sticky; s != nil && c.g.d.Redis != nil {
		c.rec.StickyRule = s.rule.Name
		c.rec.StickyHit = s.hit != 0
	}
}

// finishSticky updates hit/miss/rebind counters, renews the binding of a
// request its account served, and gives back a binding this request made for
// an account that did not serve it. A request served elsewhere (it overflowed)
// leaves the binding alone.
func (c *call) finishSticky(ctx context.Context, accountID int64, success bool) {
	s := c.sticky
	if s == nil || c.g.d.Redis == nil {
		return
	}
	c.stampSticky()
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 500*time.Millisecond)
	defer cancel()
	if !success && s.claimed != 0 && ctx.Err() == nil {
		if err := c.releaseBinding(rctx, s.claimed); err != nil {
			slog.WarnContext(ctx, "gateway: release sticky binding", "err", err)
		}
	}
	pipe := c.g.d.Redis.Pipeline()
	stats := stickyStatsKey(s.rule.Name)
	if s.hit != 0 {
		pipe.HIncrBy(rctx, stats, "hits", 1)
	} else {
		pipe.HIncrBy(rctx, stats, "misses", 1)
	}
	if success && accountID > 0 && accountID == s.bound {
		pipe.PExpire(rctx, s.key, s.ttl)
		// A dropped binding (its account is gone) makes a new binding, not a rebind.
		if s.initialBound != 0 && s.initialBound != accountID && (s.released || c.failurePolicy != nil) {
			pipe.HIncrBy(rctx, stats, "rebinds", 1)
		}
	}
	if _, err := pipe.Exec(rctx); err != nil {
		slog.WarnContext(ctx, "gateway: update sticky binding", "err", err)
	}
}
