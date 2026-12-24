package account

import (
	"context"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
)

// Account lifecycle event types the core delivers to the plugin.
const (
	EventAccountDeleted       = "account.deleted"
	EventAccountStatusChanged = "account.status_changed"
	EventAccountUpdated       = "account.updated"
)

// AccountEvent is one decoded core account event of a codex account.
type AccountEvent struct {
	Type      string
	AccountID int64
	// Status is the new status of account.status_changed, lower-cased.
	Status string
	// ChangedFields are the fields an operator's edit changed, lower-cased.
	// The core's own token renewal sends account.updated without them.
	ChangedFields []string
}

// Changed reports whether field is among the event's changed fields.
func (e AccountEvent) Changed(field string) bool { return slices.Contains(e.ChangedFields, field) }

// AccountEvents decodes events, keeping those with an account id that are
// not addressed to another plugin.
func AccountEvents(events []*pluginv1.Event) []AccountEvent {
	out := make([]AccountEvent, 0, len(events))
	for _, ev := range events {
		payload := ev.GetPayloadJson()
		if pk := strings.TrimSpace(gjson.Get(payload, "plugin_key").String()); pk != "" && pk != "codex" {
			continue
		}
		e := AccountEvent{
			Type:      ev.GetType(),
			AccountID: gjson.Get(payload, "account_id").Int(),
			Status:    strings.ToLower(strings.TrimSpace(gjson.Get(payload, "status").String())),
		}
		if e.AccountID <= 0 {
			continue
		}
		if cf := gjson.Get(payload, "changed_fields"); cf.IsArray() {
			for _, f := range cf.Array() {
				e.ChangedFields = append(e.ChangedFields, strings.ToLower(strings.TrimSpace(f.String())))
			}
		}
		out = append(out, e)
	}
	return out
}

// HandleAccountEvents evicts per-account KV and in-memory state when an account
// is deleted or its credentials change, and refreshes in-memory automation
// policies when account settings change.
func (s *Service) HandleAccountEvents(ctx context.Context, events []AccountEvent) {
	needPolicySync := false
	for _, e := range events {
		switch e.Type {
		case EventAccountDeleted:
			k := accountKey(e.AccountID)
			s.subs.Delete(ctx, e.AccountID)
			s.resets.Delete(ctx, e.AccountID)
			s.credits.Delete(ctx, e.AccountID)
			s.deleteEntry(ctx, KVAutoResetNamespace, k)
			s.deleteEntry(ctx, KVAutoHistoryNamespace, k)
			s.purgeLocalAccountState(e.AccountID)
			s.publishAutoResetBroadcast(ctx, e.AccountID)
		case EventAccountUpdated:
			if e.Changed("credentials") {
				s.subs.Delete(ctx, e.AccountID)
				s.resets.Delete(ctx, e.AccountID)
				s.credits.Delete(ctx, e.AccountID)
			}
			if len(e.ChangedFields) == 0 || e.Changed("settings") {
				needPolicySync = true
			}
		}
	}
	if needPolicySync {
		s.SyncAccountPolicies(ctx)
	}
}

func (s *Service) purgeLocalAccountState(id int64) {
	if s == nil || id <= 0 {
		return
	}
	s.policyMu.Lock()
	delete(s.policies, id)
	s.policyMu.Unlock()

	s.obsMu.Lock()
	delete(s.observedWindows, id)
	delete(s.creditsMemo, id)
	delete(s.shieldLogged, id)
	s.obsMu.Unlock()

	s.resetMu.Lock()
	delete(s.resetCache, id)
	s.resetMu.Unlock()
}
