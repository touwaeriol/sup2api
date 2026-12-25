package guard

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"regexp/syntax"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gorm.io/gorm"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/textutil"

	"github.com/Sub2API-Devs/sup2api/next/plugins/guard/internal/model"
)

// Rule kinds.
const (
	KindKeyword = "keyword"
	KindRegex   = "regex"
)

const (
	maxRules        = 500
	maxPatternLen   = 1000
	maxNameLen      = 100
	maxFastLiterals = 16
)

// Rule is one blocking rule as stored in plg_guard__rules.
type Rule struct {
	ID        int64     `json:"id,omitempty"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	Pattern   string    `json:"pattern"`
	Enabled   bool      `json:"enabled"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
}

// compiledRule is a rule ready for matching.
type compiledRule struct {
	Rule
	lower         string         // keyword, lower-cased
	re            *regexp.Regexp // exact RE2 fallback
	lowerLiterals []string       // fast path for (?i) ASCII literal / alternation on asciiFoldSafe text
	lowerRe       *regexp.Regexp // fast path for general (?i) ASCII regex on asciiFoldSafe text
}

// match returns the byte offset of the first match or -1.
func (r *compiledRule) match(text, lowerText string, foldSafe bool) int {
	if r.re == nil {
		return strings.Index(lowerText, r.lower)
	}
	if foldSafe && len(r.lowerLiterals) > 0 {
		return indexFirstLiteral(lowerText, r.lowerLiterals)
	}
	re, target := r.re, text
	if foldSafe && r.lowerRe != nil {
		re, target = r.lowerRe, lowerText
	}
	if loc := re.FindStringIndex(target); loc != nil {
		return loc[0]
	}
	return -1
}

func indexFirstLiteral(s string, lits []string) int {
	best := -1
	for _, lit := range lits {
		off := strings.Index(s, lit)
		if off >= 0 && (best < 0 || off < best) {
			best = off
		}
		if best == 0 {
			return 0
		}
	}
	return best
}

// ruleSet is an immutable snapshot of the enabled rules.
type ruleSet struct {
	rules        []*compiledRule
	hasFastRegex bool
}

func compile(rules []Rule) (*ruleSet, error) {
	rs := &ruleSet{}
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		cr := &compiledRule{Rule: r}
		switch r.Kind {
		case KindRegex:
			if err := compileRegex(cr); err != nil {
				return nil, fmt.Errorf("rule %d: %w", r.ID, err)
			}
			if len(cr.lowerLiterals) > 0 || cr.lowerRe != nil {
				rs.hasFastRegex = true
			}
		default:
			cr.lower = strings.ToLower(r.Pattern)
		}
		rs.rules = append(rs.rules, cr)
	}
	return rs, nil
}

// compileRegex compiles cr.re as the exact fallback and, when cr.Pattern is
// case-insensitive on ASCII letters, prepares cr.lowerLiterals or cr.lowerRe
// for matching against strings.ToLower(text) when asciiFoldSafe(text) holds.
func compileRegex(cr *compiledRule) error {
	re, err := regexp.Compile(cr.Pattern)
	if err != nil {
		return err
	}
	cr.re = re
	ast, err := syntax.Parse(cr.Pattern, syntax.Perl)
	if err != nil || !canLowerASCII(ast) || !hasFoldedASCII(ast) {
		return nil
	}
	if lits, ok := extractLowerLiterals(ast); ok && len(lits) > 0 {
		cr.lowerLiterals = lits
		return nil
	}
	if lowerRe, err := regexp.Compile(toLowerAST(ast).String()); err == nil {
		cr.lowerRe = lowerRe
	}
	return nil
}

// asciiFoldSafe reports whether strings.ToLower(text) preserves every byte
// offset and changes only ASCII 'A'..'Z' (no invalid UTF-8 and no non-ASCII
// rune that participates in case folding, such as U+017F 'ſ', U+0130 'İ' or
// U+212A 'K'). Plain ASCII and caseless scripts such as CJK return true.
func asciiFoldSafe(text string) bool {
	for i := 0; i < len(text); {
		if text[i] < utf8.RuneSelf {
			i++
			continue
		}
		r, width := utf8.DecodeRuneInString(text[i:])
		if r == utf8.RuneError && width == 1 {
			return false
		}
		if unicode.SimpleFold(r) != r || unicode.ToLower(r) != r {
			return false
		}
		i += width
	}
	return true
}

func isASCIILetter(r rune) bool {
	return ('A' <= r && r <= 'Z') || ('a' <= r && r <= 'z')
}

func toLowerASCII(r rune) rune {
	if 'A' <= r && r <= 'Z' {
		return r + ('a' - 'A')
	}
	return r
}

func isUnreachableInLower(r rune) bool {
	return ('A' <= r && r <= 'Z') || r == '\u017f' || r == '\u212a'
}

func inCharClass(r rune, pairs []rune) bool {
	for i := 0; i+1 < len(pairs); i += 2 {
		if r < pairs[i] {
			return false
		}
		if r <= pairs[i+1] {
			return true
		}
	}
	return false
}

// canLowerASCII reports whether every ASCII letter in re matches
// case-insensitively and no non-ASCII literal relies on FoldCase.
func canLowerASCII(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral:
		fold := re.Flags&syntax.FoldCase != 0
		for _, r := range re.Rune {
			if isASCIILetter(r) && !fold {
				return false
			}
			if r >= utf8.RuneSelf && fold && unicode.SimpleFold(r) != r {
				return false
			}
		}
		return true
	case syntax.OpCharClass:
		for c := rune('a'); c <= 'z'; c++ {
			if inCharClass(c, re.Rune) != inCharClass(c-('a'-'A'), re.Rune) {
				return false
			}
		}
		return true
	default:
		for _, sub := range re.Sub {
			if !canLowerASCII(sub) {
				return false
			}
		}
		return true
	}
}

func hasFoldedASCII(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase == 0 {
			return false
		}
		for _, r := range re.Rune {
			if isASCIILetter(r) {
				return true
			}
		}
		return false
	case syntax.OpCharClass:
		for c := rune('A'); c <= 'Z'; c++ {
			if inCharClass(c, re.Rune) {
				return true
			}
		}
		return false
	default:
		for _, sub := range re.Sub {
			if hasFoldedASCII(sub) {
				return true
			}
		}
		return false
	}
}

// extractLowerLiterals extracts the exact set of lowercased literal strings
// matched by re when re is an unanchored literal or finite alternation/concat
// of literals (up to maxFastLiterals).
func extractLowerLiterals(re *syntax.Regexp) ([]string, bool) {
	switch re.Op {
	case syntax.OpLiteral:
		return extractLiteral(re.Rune)
	case syntax.OpCapture:
		return extractLowerLiterals(re.Sub[0])
	case syntax.OpCharClass:
		return extractCharClassLiterals(re.Rune)
	case syntax.OpAlternate:
		return extractAlternateLiterals(re.Sub)
	case syntax.OpConcat:
		return extractConcatLiterals(re.Sub)
	default:
		return nil, false
	}
}

func extractLiteral(runes []rune) ([]string, bool) {
	if len(runes) == 0 {
		return nil, false
	}
	var b strings.Builder
	b.Grow(len(runes))
	for _, r := range runes {
		if !utf8.ValidRune(r) {
			return nil, false
		}
		b.WriteRune(toLowerASCII(r))
	}
	return []string{b.String()}, true
}

func extractCharClassLiterals(pairs []rune) ([]string, bool) {
	var out []string
	for i := 0; i+1 < len(pairs); i += 2 {
		var ok bool
		out, ok = appendClassRangeLiterals(out, pairs[i], pairs[i+1])
		if !ok {
			return nil, false
		}
	}
	return out, len(out) > 0
}

func appendClassRangeLiterals(out []string, lo, hi rune) ([]string, bool) {
	for r := lo; r <= hi; r++ {
		if !utf8.ValidRune(r) {
			return nil, false
		}
		if isUnreachableInLower(r) {
			continue
		}
		if len(out) >= maxFastLiterals {
			return nil, false
		}
		out = append(out, string(r))
	}
	return out, true
}

func extractAlternateLiterals(subs []*syntax.Regexp) ([]string, bool) {
	if len(subs) == 0 {
		return nil, false
	}
	var out []string
	seen := make(map[string]bool)
	for _, sub := range subs {
		lits, ok := extractLowerLiterals(sub)
		if !ok {
			return nil, false
		}
		out, ok = appendUniqueLiterals(out, seen, lits, "")
		if !ok {
			return nil, false
		}
	}
	return out, len(out) > 0
}

func extractConcatLiterals(subs []*syntax.Regexp) ([]string, bool) {
	if len(subs) == 0 {
		return nil, false
	}
	acc := []string{""}
	for _, sub := range subs {
		lits, ok := extractLowerLiterals(sub)
		if !ok || len(acc)*len(lits) > maxFastLiterals {
			return nil, false
		}
		next := make([]string, 0, len(acc)*len(lits))
		seen := make(map[string]bool, len(acc)*len(lits))
		for _, prefix := range acc {
			next, _ = appendUniqueLiterals(next, seen, lits, prefix)
		}
		acc = next
	}
	return acc, len(acc) > 0
}

func appendUniqueLiterals(out []string, seen map[string]bool, lits []string, prefix string) ([]string, bool) {
	for _, lit := range lits {
		v := prefix + lit
		if seen[v] {
			continue
		}
		if len(out) >= maxFastLiterals {
			return nil, false
		}
		seen[v] = true
		out = append(out, v)
	}
	return out, true
}

func toLowerAST(re *syntax.Regexp) *syntax.Regexp {
	out := new(syntax.Regexp)
	*out = *re
	out.Flags = re.Flags &^ syntax.FoldCase
	switch re.Op {
	case syntax.OpLiteral:
		out.Rune = make([]rune, len(re.Rune))
		for i, r := range re.Rune {
			out.Rune[i] = toLowerASCII(r)
		}
	case syntax.OpCharClass:
		out.Rune = simplifyLowerCharClass(re.Rune)
	}
	if len(re.Sub) > 0 {
		out.Sub = make([]*syntax.Regexp, len(re.Sub))
		for i, sub := range re.Sub {
			out.Sub[i] = toLowerAST(sub)
		}
	}
	return out
}

func simplifyLowerCharClass(pairs []rune) []rune {
	if len(pairs) >= 2 && pairs[0] == 0 && pairs[len(pairs)-1] == unicode.MaxRune {
		out := addRange(pairs, 'A', 'Z')
		out = addRange(out, '\u017f', '\u017f')
		out = addRange(out, '\u212a', '\u212a')
		return out
	}
	out := subtractRange(pairs, 'A', 'Z')
	out = subtractRange(out, '\u017f', '\u017f')
	out = subtractRange(out, '\u212a', '\u212a')
	return out
}

func subtractRange(pairs []rune, dLo, dHi rune) []rune {
	out := make([]rune, 0, len(pairs))
	for i := 0; i+1 < len(pairs); i += 2 {
		lo, hi := pairs[i], pairs[i+1]
		if hi < dLo || lo > dHi {
			out = append(out, lo, hi)
			continue
		}
		if lo < dLo {
			out = append(out, lo, dLo-1)
		}
		if hi > dHi {
			out = append(out, dHi+1, hi)
		}
	}
	return out
}

func addRange(pairs []rune, aLo, aHi rune) []rune {
	out := make([]rune, 0, len(pairs)+2)
	inserted := false
	appendPair := func(lo, hi rune) {
		if n := len(out); n >= 2 && lo <= out[n-1]+1 {
			if hi > out[n-1] {
				out[n-1] = hi
			}
			return
		}
		out = append(out, lo, hi)
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		lo, hi := pairs[i], pairs[i+1]
		if !inserted && aLo <= lo {
			appendPair(aLo, aHi)
			inserted = true
		}
		appendPair(lo, hi)
	}
	if !inserted {
		appendPair(aLo, aHi)
	}
	return out
}

// ruleInput accepts "type" as an alias of "kind" and an optional name.
type ruleInput struct {
	ID      int64  `json:"id,omitempty"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Type    string `json:"type"`
	Pattern string `json:"pattern"`
	Enabled *bool  `json:"enabled"`
}

// validateRules normalizes and validates a PUT /rules payload.
func validateRules(in []ruleInput) ([]Rule, pluginsdk.FieldErrors) {
	var errs pluginsdk.FieldErrors
	if len(in) > maxRules {
		return nil, errs.Add("rules", "too_many", fmt.Sprintf("at most %d rules / 最多 %d 条规则", maxRules, maxRules))
	}
	out := make([]Rule, 0, len(in))
	seen := map[int64]bool{}
	for i, r := range in {
		f := func(name string) string { return fmt.Sprintf("rules[%d].%s", i, name) }
		kind := strings.ToLower(strings.TrimSpace(r.Kind))
		if kind == "" {
			kind = strings.ToLower(strings.TrimSpace(r.Type))
		}
		if kind == "" {
			kind = KindKeyword
		}
		rule := Rule{ID: r.ID, Name: strings.TrimSpace(r.Name), Kind: kind, Pattern: r.Pattern, Enabled: r.Enabled == nil || *r.Enabled}
		if rule.ID < 0 || (rule.ID > 0 && seen[rule.ID]) {
			errs = errs.Add(f("id"), "invalid", "duplicate or invalid id / id 重复或无效")
		}
		seen[rule.ID] = true
		switch kind {
		case KindKeyword:
			rule.Pattern = strings.TrimSpace(rule.Pattern)
		case KindRegex:
			if _, err := regexp.Compile(rule.Pattern); err != nil {
				errs = errs.Add(f("pattern"), "regex", "invalid regular expression: "+err.Error()+" / 正则表达式无效")
			}
		default:
			errs = errs.Add(f("kind"), "enum", "kind must be keyword or regex / 类型必须是 keyword 或 regex")
		}
		if rule.Pattern == "" {
			errs = errs.Add(f("pattern"), "required", "pattern is required / 请填写匹配内容")
		} else if len(rule.Pattern) > maxPatternLen {
			errs = errs.Add(f("pattern"), "too_long", fmt.Sprintf("pattern exceeds %d bytes / 匹配内容超过 %d 字节", maxPatternLen, maxPatternLen))
		}
		if rule.Name == "" {
			rule.Name = textutil.TruncateRunes(rule.Pattern, 40)
		}
		if utf8.RuneCountInString(rule.Name) > maxNameLen {
			errs = errs.Add(f("name"), "too_long", fmt.Sprintf("name exceeds %d characters / 名称超过 %d 个字符", maxNameLen, maxNameLen))
		}
		out = append(out, rule)
	}
	return out, errs
}

func (p *Plugin) loadRules(ctx context.Context) ([]Rule, error) {
	db, err := p.db(ctx)
	if err != nil {
		return nil, err
	}
	var rules []Rule // Find makes it [] when there is no rule
	err = db.Model(&model.Rule{}).Select("id, name, kind, pattern, enabled, updated_at").Order("id").Find(&rules).Error
	return rules, err
}

// reloadRules reads the rules table and swaps the matcher snapshot.
func (p *Plugin) reloadRules(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p.ruleReloadMu.Lock()
	p.ruleReloadSeq++
	seq := p.ruleReloadSeq
	p.ruleReloadMu.Unlock()
	rules, err := p.loadRules(ctx)
	if err != nil {
		return err
	}
	rs, err := compile(rules)
	if err != nil {
		return err
	}
	// Newer reloads invalidate in-flight SELECTs before publishing. Polls,
	// broadcasts and PUT-triggered refreshes cannot restore an old matcher.
	p.ruleReloadMu.Lock()
	defer p.ruleReloadMu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if seq == p.ruleReloadSeq {
		p.rules.Store(rs)
	}
	return nil
}

// getRules serves GET /rules.
func (p *Plugin) getRules(ctx context.Context, _ *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	rules, err := p.loadRules(ctx)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusServiceUnavailable, "unavailable", err.Error()), nil
	}
	return pluginsdk.DataResponse(rules), nil
}

// putRules serves PUT /rules: replaces the whole rule set. Body is
// {"rules": [...]} or a bare array. Rules without id are created; existing
// rules missing from the list are deleted. Concurrent PUTs (other admins,
// other nodes) are serialized: the last one replaces the set as a whole.
func (p *Plugin) putRules(ctx context.Context, req *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	var in []ruleInput
	body := strings.TrimSpace(string(req.GetBody()))
	if strings.HasPrefix(body, "[") {
		if err := json.Unmarshal([]byte(body), &in); err != nil {
			return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_argument", "invalid JSON body / 请求体不是合法 JSON"), nil
		}
	} else {
		var wrapper struct {
			Rules []ruleInput `json:"rules"`
		}
		if err := json.Unmarshal([]byte(body), &wrapper); err != nil {
			return pluginsdk.ErrorResponse(http.StatusBadRequest, "invalid_argument", "invalid JSON body / 请求体不是合法 JSON"), nil
		}
		in = wrapper.Rules
	}
	rules, errs := validateRules(in)
	if len(errs) > 0 {
		return pluginsdk.FieldErrorResponse("invalid rules / 规则无效", errs), nil
	}
	db, err := p.db(ctx)
	if err != nil {
		return pluginsdk.ErrorResponse(http.StatusServiceUnavailable, "unavailable", err.Error()), nil
	}
	err = db.Transaction(func(tx *gorm.DB) error {
		return replaceRules(tx, rules)
	})
	if err != nil {
		return nil, err
	}
	// Committed: the other nodes reload now (best effort), this one below.
	p.publishRulesChanged(ctx)
	if err := p.reloadRules(ctx); err != nil {
		return nil, err
	}
	return p.getRules(ctx, req)
}

// replaceRules writes the whole rule set inside tx: rules with an id are
// updated (or created when that id is gone), and every rule missing from the
// list is deleted.
//
// The table lock serializes whole-set replacements so the last save wins as a
// whole. Without it two PUTs on two nodes interleave under READ COMMITTED:
// each DELETE misses the rows the other one inserts, so both sets' new rules
// survive (or the two DELETEs deadlock on each other's rows). SHARE ROW
// EXCLUSIVE conflicts with itself and with row writes, not with plain
// SELECTs, so rule reloads and GET /rules are not blocked. Taking it needs
// UPDATE/DELETE on rules, which this handler needs anyway; the plugin's
// database role, which its connections log in as, owns the table.
//
// A table lock rather than a cluster lock (host "lock" permission): those live
// in Redis, are not fenced and are not part of this transaction - a holder
// that stalls past its ttl would overlap the next one again. This one is held
// by the transaction itself and released on commit or rollback, exactly the
// span to protect. Not pg_advisory_xact_lock either: advisory keys are
// database-wide, shared with the core and every other plugin.
func replaceRules(tx *gorm.DB, rules []Rule) error {
	if err := pgdb.LockTable(tx, model.Prefix+"rules"); err != nil {
		return err
	}
	// Never nil: a NULL array matches no row, and nothing would be deleted.
	keep := make(pgdb.Array[int64], 0, len(rules))
	for _, r := range rules {
		if r.ID > 0 {
			keep = append(keep, r.ID)
		}
	}
	if err := tx.Where("NOT (id = ANY(?))", keep).Delete(&model.Rule{}).Error; err != nil {
		return err
	}
	for _, r := range rules {
		if err := upsertRule(tx, r); err != nil {
			return err
		}
	}
	return nil
}

// columns are the stored fields of r as a map: created from a model.Rule,
// a disabled rule would get the column default (true) instead.
func (r Rule) columns() map[string]any {
	return map[string]any{"name": r.Name, "kind": r.Kind, "pattern": r.Pattern, "enabled": r.Enabled}
}

// upsertRule updates an existing rule, creating it when its id is unknown
// (deleted meanwhile) and skipping the write when nothing changed.
func upsertRule(tx *gorm.DB, r Rule) error {
	if r.ID > 0 {
		set := r.columns()
		set["updated_at"] = gorm.Expr("now()")
		res := tx.Model(&model.Rule{}).
			Where("id = ? AND (name, kind, pattern, enabled) IS DISTINCT FROM (?, ?, ?, ?)", r.ID, r.Name, r.Kind, r.Pattern, r.Enabled).
			Updates(set)
		if res.Error != nil || res.RowsAffected > 0 {
			return res.Error
		}
		exists, err := pgdb.Exists(tx, tx.Model(&model.Rule{}).Where("id = ?", r.ID))
		if err != nil {
			return err
		}
		if exists {
			return nil
		}
		// Unknown id (deleted meanwhile): create it as a new rule.
	}
	return tx.Model(&model.Rule{}).Create(r.columns()).Error
}
