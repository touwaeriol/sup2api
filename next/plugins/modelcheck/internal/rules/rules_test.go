package rules

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func known(id string) bool { return id == "ikale" || id == "other" }

func TestDefaultNormalizes(t *testing.T) {
	c := Default()
	if err := c.Normalize(known); err != nil {
		t.Fatal(err)
	}
	if !c.Enabled || c.Verifier != "ikale" || *c.AccountStatuses != DefaultAccountStatuses() || c.ScheduleMode != ScheduleOff || c.Every != "24h" ||
		c.Cron != "" || c.TriggerOnAdd || c.AutoDisableOnMismatch || len(c.Groups) != 0 || len(c.Accounts) != 0 {
		t.Fatalf("default = %+v", c)
	}
}

func TestNormalizeRefusals(t *testing.T) {
	cases := map[string]struct {
		mutate func(*Config)
		want   string
	}{
		"verifier":       {func(c *Config) { c.Verifier = "nope" }, "verifier: unknown"},
		"schedule":       {func(c *Config) { c.ScheduleMode = "hourly" }, "schedule_mode"},
		"every short":    {func(c *Config) { c.ScheduleMode, c.Every = ScheduleEvery, "5m" }, "every: must be at least"},
		"every garbage":  {func(c *Config) { c.ScheduleMode, c.Every = ScheduleEvery, "daily" }, "every: invalid"},
		"cron fields":    {func(c *Config) { c.ScheduleMode, c.Cron = ScheduleCron, "0 3 * *" }, "cron: must have 5 fields"},
		"cron value":     {func(c *Config) { c.ScheduleMode, c.Cron = ScheduleCron, "0 25 * * *" }, "cron:"},
		"group id":       {func(c *Config) { c.Groups = []GroupRule{{Scope: ScopeAll, Models: []string{"m"}}} }, "groups[0].group_id"},
		"group models":   {func(c *Config) { c.Groups = []GroupRule{{GroupID: 1, Scope: ScopeAll, Models: []string{" "}}} }, "groups[0].models"},
		"group scope":    {func(c *Config) { c.Groups = []GroupRule{{GroupID: 1, Scope: "some", Models: []string{"m"}}} }, "groups[0].scope"},
		"group accounts": {func(c *Config) { c.Groups = []GroupRule{{GroupID: 1, Scope: ScopeAccounts, Models: []string{"m"}}} }, "groups[0].account_ids"},
		"group verifier": {func(c *Config) {
			c.Groups = []GroupRule{{GroupID: 1, Scope: ScopeAll, Models: []string{"m"}, Verifier: "x"}}
		}, "groups[0].verifier"},
		"account key":   {func(c *Config) { c.Accounts = map[string]AccountOverride{"07": {Mode: ModeExempt}} }, "the key must be an account id"},
		"account mode":  {func(c *Config) { c.Accounts = map[string]AccountOverride{"7": {Mode: "maybe"}} }, "accounts.7.mode"},
		"custom models": {func(c *Config) { c.Accounts = map[string]AccountOverride{"7": {Mode: ModeCustom}} }, "accounts.7.models"},
	}
	for name, tc := range cases {
		c := Default()
		tc.mutate(&c)
		err := c.Normalize(known)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestNormalizeCleans(t *testing.T) {
	c := Default()
	c.ScheduleMode, c.Every = ScheduleEvery, " 12h "
	c.Groups = []GroupRule{
		{GroupID: 1, Scope: ScopeAll, AccountIDs: []int64{3}, Models: []string{" gpt-5 ", "GPT-5", "", "o3"}},
		{GroupID: 2, Scope: ScopeAccounts, AccountIDs: []int64{9, 3, 9, -1}, Models: []string{"m"}},
	}
	c.Accounts = map[string]AccountOverride{
		"5": {Mode: ModeFollow},
		"6": {Mode: ModeExempt, Models: []string{"x"}},
		"7": {Mode: ModeCustom, Models: []string{"a", "a "}},
	}
	if err := c.Normalize(known); err != nil {
		t.Fatal(err)
	}
	if c.Every != "12h" {
		t.Errorf("every %q", c.Every)
	}
	if !reflect.DeepEqual(c.Groups[0].Models, []string{"gpt-5", "o3"}) || len(c.Groups[0].AccountIDs) != 0 {
		t.Errorf("group 0 = %+v", c.Groups[0])
	}
	if !reflect.DeepEqual(c.Groups[1].AccountIDs, []int64{3, 9}) {
		t.Errorf("group 1 = %+v", c.Groups[1])
	}
	if _, ok := c.Accounts["5"]; ok {
		t.Error("follow was stored")
	}
	if len(c.Accounts["6"].Models) != 0 || !reflect.DeepEqual(c.Accounts["7"].Models, []string{"a"}) {
		t.Errorf("accounts = %+v", c.Accounts)
	}
	c.ScheduleMode, c.Cron = ScheduleCron, "30 3 * * 1"
	if err := c.Normalize(known); err != nil {
		t.Errorf("cron: %v", err)
	}
}

func TestInspectable(t *testing.T) {
	native := []string{"openai.responses"}
	cases := []struct {
		name string
		a    Account
		want []string
	}{
		{"models", Account{Models: []string{"gpt-5", "gpt-image-2"}, DefaultModels: []string{"x"}, NativeProtocols: native, NonInspectableModels: []string{"gpt-image-2"}}, []string{"gpt-5"}},
		{"defaults", Account{DefaultModels: []string{"a", "b"}, NativeProtocols: native}, []string{"a", "b"}},
		{"no native protocol", Account{Models: []string{"a"}}, []string{}},
	}
	for _, tc := range cases {
		if got := tc.a.Inspectable(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func models(t Target) []string {
	out := []string{}
	for _, m := range t.Models {
		out = append(out, m.Model+"/"+m.Verifier)
	}
	return out
}

// TestTarget covers the three levels: a group for all its accounts, a
// group for chosen accounts, an account's custom and exempt overrides, and
// the accounts and models nothing verifies.
func TestTarget(t *testing.T) {
	native := []string{"openai.responses"}
	acct := func(id int64, groups ...int64) Account {
		return Account{ID: id, GroupIDs: groups, Models: []string{"gpt-5", "o3", "gpt-image-2"}, NativeProtocols: native, NonInspectableModels: []string{"gpt-image-2"}}
	}
	c := Default()
	c.Groups = []GroupRule{
		{GroupID: 1, Scope: ScopeAll, Models: []string{"gpt-5", "gpt-image-2", "unknown"}},
		{GroupID: 2, Scope: ScopeAccounts, AccountIDs: []int64{20}, Models: []string{"o3", "gpt-5"}, Verifier: "other"},
	}
	c.Accounts = map[string]AccountOverride{
		"30": {Mode: ModeCustom, Models: []string{"o3", "gpt-image-2", "free-model"}},
		"40": {Mode: ModeExempt},
	}
	if err := c.Normalize(known); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		a      Account
		want   []string
		source string
		groups []int64
	}{
		{"group all", acct(10, 1), []string{"gpt-5/ikale"}, SourceGroup, []int64{1}},
		{"group accounts and all, merged", acct(20, 1, 2), []string{"gpt-5/ikale", "o3/other"}, SourceGroup, []int64{1, 2}},
		{"group accounts, not chosen", acct(21, 2), []string{}, "", nil},
		{"no group", acct(22, 9), []string{}, "", nil},
		{"custom", acct(30, 1), []string{"o3/ikale"}, SourceAccount, nil},
		{"custom on an unrestricted account", Account{ID: 30, NativeProtocols: native, NonInspectableModels: []string{"gpt-image-2"}}, []string{"o3/ikale", "free-model/ikale"}, SourceAccount, nil},
		{"exempt", acct(40, 1), []string{}, "", nil},
		{"no native protocol", Account{ID: 50, GroupIDs: []int64{1}, Models: []string{"gpt-5"}}, []string{}, "", nil},
	}
	for _, tc := range cases {
		got := c.Target(tc.a)
		if !reflect.DeepEqual(models(got), tc.want) || got.Source != tc.source || !reflect.DeepEqual(got.SourceGroupIDs, tc.groups) {
			t.Errorf("%s: %v %q %v, want %v %q %v", tc.name, models(got), got.Source, got.SourceGroupIDs, tc.want, tc.source, tc.groups)
		}
	}
	c.Enabled = false
	if got := c.Target(acct(10, 1)); len(got.Models) != 0 {
		t.Errorf("disabled: %v", models(got))
	}
}

// TestRoundsIgnored: a document saved before 0.3.4 with "rounds" reads and
// normalizes as before, and saving it no longer writes the field.
func TestRoundsIgnored(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"enabled":true,"verifier":"ikale","rounds":3,"schedule_mode":"every","every":"6h","groups":[],"accounts":{}}`), &c); err != nil {
		t.Fatal(err)
	}
	if err := c.Normalize(known); err != nil || !c.Enabled || c.Every != "6h" {
		t.Fatalf("config %+v: %v", c, err)
	}
	out, err := json.Marshal(c)
	if err != nil || strings.Contains(string(out), "rounds") {
		t.Fatalf("saved %s %v", out, err)
	}
}

// TestVerifies: each status follows its switch; a status the core does not
// write is never verified; no switches is the default (active and
// automatically disabled).
func TestVerifies(t *testing.T) {
	statuses := []string{StatusActive, StatusDisabled, StatusAutoDisabled, "error"}
	for _, c := range []struct {
		sw   *AccountStatuses
		want []bool
	}{
		{nil, []bool{true, false, true, false}},
		{&AccountStatuses{Active: true, Disabled: true, AutoDisabled: true}, []bool{true, true, true, false}},
		{&AccountStatuses{}, []bool{false, false, false, false}},
		{&AccountStatuses{Disabled: true}, []bool{false, true, false, false}},
	} {
		cfg := Config{AccountStatuses: c.sw}
		for i, s := range statuses {
			if got := cfg.Verifies(s); got != c.want[i] {
				t.Errorf("%+v: Verifies(%s) = %v", c.sw, s, got)
			}
		}
	}
	// A document without the field normalizes to the default and saves it.
	var c Config
	if err := json.Unmarshal([]byte(`{"enabled":true,"groups":[],"accounts":{}}`), &c); err != nil {
		t.Fatal(err)
	}
	if err := c.Normalize(known); err != nil || c.AccountStatuses == nil || *c.AccountStatuses != DefaultAccountStatuses() {
		t.Fatalf("normalized %+v %v", c.AccountStatuses, err)
	}
}
