// Package rules is the configuration of model verification and the rules
// that pick, for an account, the models to verify: an account override,
// else the group rules that reach it.
package rules

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/Sub2API-Devs/sup2api/next/plugins/modelcheck/internal/verifier"
)

// Schedule modes.
const (
	ScheduleOff   = "off"
	ScheduleEvery = "every"
	ScheduleCron  = "cron"
)

// Group rule scopes.
const (
	ScopeAll      = "all"
	ScopeAccounts = "accounts"
)

// Account override modes. ModeFollow is never stored: it removes the
// override.
const (
	ModeFollow = "follow"
	ModeCustom = "custom"
	ModeExempt = "exempt"
)

// Target sources.
const (
	SourceAccount = "account"
	SourceGroup   = "group"
)

// MinEvery is the shortest period of the periodic verification.
const MinEvery = 10 * time.Minute

// Config is the configuration document. A document saved before 0.3.4 may
// carry "rounds" (one verification now sends one batch of probes): it is
// ignored on reading and no longer written.
type Config struct {
	Enabled               bool   `json:"enabled"`
	Verifier              string `json:"verifier"`
	ScheduleMode          string `json:"schedule_mode"`
	Every                 string `json:"every"`
	Cron                  string `json:"cron"`
	TriggerOnAdd          bool   `json:"trigger_on_add"`
	AutoDisableOnMismatch bool   `json:"auto_disable_on_mismatch"`
	// AccountStatuses picks the account statuses verified; a document
	// saved before 0.3.4 has none and takes DefaultAccountStatuses.
	AccountStatuses *AccountStatuses           `json:"account_statuses"`
	Groups          []GroupRule                `json:"groups"`
	Accounts        map[string]AccountOverride `json:"accounts"`
}

// Account statuses of the directory (InspectableAccount.status): the core
// writes only these three; an automatic disable (usage limit, mismatch, ...)
// is auto_disabled whatever its release time.
const (
	StatusActive       = "active"
	StatusDisabled     = "disabled"
	StatusAutoDisabled = "auto_disabled"
)

// AccountStatuses tells, per account status, whether its accounts are
// verified (queued and probed).
type AccountStatuses struct {
	Active       bool `json:"active"`
	Disabled     bool `json:"disabled"`
	AutoDisabled bool `json:"auto_disabled"`
}

// DefaultAccountStatuses is the behaviour before the setting: an
// administrator's disable is skipped, an automatic one verified still, so
// that the plugin can lift its own disable once the account matches again.
func DefaultAccountStatuses() AccountStatuses {
	return AccountStatuses{Active: true, AutoDisabled: true}
}

// Verifies reports whether accounts of status are verified; a status the
// core does not write is never.
func (c Config) Verifies(status string) bool {
	s := DefaultAccountStatuses()
	if c.AccountStatuses != nil {
		s = *c.AccountStatuses
	}
	switch status {
	case StatusActive:
		return s.Active
	case StatusDisabled:
		return s.Disabled
	case StatusAutoDisabled:
		return s.AutoDisabled
	}
	return false
}

// GroupRule verifies Models on the accounts of a group: all of them, or
// the listed ones.
type GroupRule struct {
	GroupID    int64    `json:"group_id"`
	Scope      string   `json:"scope"`
	AccountIDs []int64  `json:"account_ids"`
	Models     []string `json:"models"`
	Verifier   string   `json:"verifier,omitempty"`
}

// AccountOverride replaces the group rules for one account.
type AccountOverride struct {
	Mode     string   `json:"mode"`
	Models   []string `json:"models"`
	Verifier string   `json:"verifier,omitempty"`
}

// Default is the configuration before one is saved.
func Default() Config {
	return Config{
		Enabled:         true,
		Verifier:        "ikale",
		ScheduleMode:    ScheduleOff,
		Every:           "24h",
		AccountStatuses: new(DefaultAccountStatuses()),
		Groups:          []GroupRule{},
		Accounts:        map[string]AccountOverride{},
	}
}

// Normalize fills the defaults, cleans the lists and checks every field;
// known tells the registered verifier ids.
func (c *Config) Normalize(known func(string) bool) error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if c.Verifier == "" {
		c.Verifier = Default().Verifier
	}
	if !known(c.Verifier) {
		bad("verifier: unknown verifier %q", c.Verifier)
	}
	if c.AccountStatuses == nil {
		c.AccountStatuses = new(DefaultAccountStatuses())
	}
	if c.ScheduleMode == "" {
		c.ScheduleMode = ScheduleOff
	}
	c.Every, c.Cron = strings.TrimSpace(c.Every), strings.TrimSpace(c.Cron)
	if c.Every == "" {
		c.Every = Default().Every
	}
	switch c.ScheduleMode {
	case ScheduleOff:
	case ScheduleEvery:
		if _, err := c.EveryDuration(); err != nil {
			bad("every: %v", err)
		}
	case ScheduleCron:
		if err := CheckCron(c.Cron); err != nil {
			bad("cron: %v", err)
		}
	default:
		bad("schedule_mode: must be off, every or cron")
	}
	if c.Groups == nil {
		c.Groups = []GroupRule{}
	}
	for i := range c.Groups {
		g := &c.Groups[i]
		f := fmt.Sprintf("groups[%d]", i)
		if g.GroupID <= 0 {
			bad("%s.group_id: must be a group id", f)
		}
		g.Models = CleanModels(g.Models)
		if len(g.Models) == 0 {
			bad("%s.models: at least one model", f)
		}
		g.AccountIDs = cleanIDs(g.AccountIDs)
		switch g.Scope {
		case ScopeAll:
			g.AccountIDs = []int64{}
		case ScopeAccounts:
			if len(g.AccountIDs) == 0 {
				bad("%s.account_ids: at least one account", f)
			}
		default:
			bad("%s.scope: must be all or accounts", f)
		}
		if g.Verifier != "" && !known(g.Verifier) {
			bad("%s.verifier: unknown verifier %q", f, g.Verifier)
		}
	}
	if c.Accounts == nil {
		c.Accounts = map[string]AccountOverride{}
	}
	for key, o := range c.Accounts {
		f := "accounts." + key
		if id, err := strconv.ParseInt(key, 10, 64); err != nil || id <= 0 || strconv.FormatInt(id, 10) != key {
			bad("%s: the key must be an account id", f)
		}
		if o.Mode == ModeFollow {
			delete(c.Accounts, key)
			continue
		}
		if err := o.normalize(known); err != nil {
			bad("%s.%v", f, err)
		}
		c.Accounts[key] = o
	}
	return errors.Join(errs...)
}

// NormalizeOverride checks one account override; ModeFollow passes.
func NormalizeOverride(o *AccountOverride, known func(string) bool) error {
	if o.Mode == ModeFollow {
		o.Models = []string{}
		return nil
	}
	return o.normalize(known)
}

func (o *AccountOverride) normalize(known func(string) bool) error {
	o.Models = CleanModels(o.Models)
	switch o.Mode {
	case ModeCustom:
		if len(o.Models) == 0 {
			return errors.New("models: at least one model")
		}
	case ModeExempt:
		o.Models = []string{}
	default:
		return errors.New("mode: must be follow, custom or exempt")
	}
	if o.Verifier != "" && !known(o.Verifier) {
		return fmt.Errorf("verifier: unknown verifier %q", o.Verifier)
	}
	return nil
}

// EveryDuration parses Every; it must be at least MinEvery, in whole seconds.
func (c *Config) EveryDuration() (time.Duration, error) {
	d, err := time.ParseDuration(c.Every)
	if err != nil {
		return 0, fmt.Errorf("invalid duration %q", c.Every)
	}
	if d < MinEvery {
		return 0, fmt.Errorf("must be at least %s", MinEvery)
	}
	if d%time.Second != 0 {
		return 0, errors.New("must be whole seconds")
	}
	return d, nil
}

// CheckCron checks a 5-field cron expression (UTC).
func CheckCron(expr string) error {
	if len(strings.Fields(expr)) != 5 {
		return errors.New("must have 5 fields (minute hour day-of-month month day-of-week)")
	}
	if _, err := cron.ParseStandard(expr); err != nil {
		return err
	}
	return nil
}

// CleanModels trims, drops empty names and repeats (compared
// case-insensitively), keeping the first spelling and the order.
func CleanModels(models []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, m := range models {
		m = strings.TrimSpace(m)
		k := verifier.NormalizeModel(m)
		if m == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, m)
	}
	return out
}

func cleanIDs(ids []int64) []int64 {
	out := []int64{}
	for _, id := range ids {
		if id > 0 && !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}
