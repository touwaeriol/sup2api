package codex

import (
	"context"
	"maps"
	"strings"

	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk"
)

// The agent freeze (docs/PLUGIN-CODEX.md §47.4): a one-off, operator-run
// pass (cmd/codex-freeze-agent, through the console API) that saves on every
// account without a User-Agent of its own the one it sends now, so that its
// system, architecture and terminal no longer follow the image, and the
// installation_id it already uses when it has none. The plugin itself never
// runs it.

// FrozenUserAgentField is the credential field recording the user_agent the
// freeze wrote, so that its rollback undoes only that value.
const FrozenUserAgentField = "frozen_user_agent"

// DefaultAgentPath is the route answering the User-Agent of an account
// without its own (DefaultAgent).
const DefaultAgentPath = "/agent/default"

// DefaultAgent is the answer of GET /agent/default: the User-Agent an
// account without its own sends now (the settings' value, else the built-in
// one of this host), as the upstream receives it.
type DefaultAgent struct {
	UserAgent string `json:"user_agent"`
}

func (p *Plugin) handleDefaultAgent(context.Context, *pluginv1.HTTPRequest) (*pluginv1.HTTPResponse, error) {
	return pluginsdk.DataResponse(DefaultAgent{UserAgent: p.agent(credentials{}).UserAgent}), nil
}

// FreezeAgent freezes the credentials creds of account id: a user_agent
// that is not the account's own (empty, or a former default the runtime
// already replaces with the current one: explicitUserAgent) becomes ua (also
// recorded in FrozenUserAgentField), an empty installation_id becomes
// installationID(id), the value the upstream already receives for it
// (legacyInstallationID). out is a copy; changed names the fields set, none
// when there is nothing to freeze, so a second run changes nothing.
func FreezeAgent(id int64, creds map[string]any, ua string) (out map[string]any, changed []string) {
	m := cloneCreds(creds)
	if !m.ownUserAgent() && ua != "" {
		m["user_agent"] = ua
		m[FrozenUserAgentField] = ua
		changed = append(changed, "user_agent")
	}
	if m.empty("installation_id") && id > 0 {
		m["installation_id"] = installationID(id)
		changed = append(changed, "installation_id")
	}
	return m, changed
}

// UnfreezeAgent undoes FreezeAgent on creds: the user_agent it wrote is
// removed when it is still the recorded one (an operator's later value
// stays), and so is the record. The installation_id stays: it is the value
// the upstream receives without it, and a save without one would get a new
// random id (ValidateCredentials). changed is empty for an account the
// freeze did not write.
func UnfreezeAgent(creds map[string]any) (out map[string]any, changed []string) {
	m := cloneCreds(creds)
	frozen, ok := m[FrozenUserAgentField]
	if !ok {
		return m, nil
	}
	delete(m, FrozenUserAgentField)
	if ua, isStr := m["user_agent"].(string); isStr && ua == frozen {
		delete(m, "user_agent")
		changed = append(changed, "user_agent")
	}
	return m, append(changed, FrozenUserAgentField)
}

func cloneCreds(creds map[string]any) credMap {
	if creds == nil {
		return credMap{}
	}
	return credMap(maps.Clone(creds))
}

// ownUserAgent reports whether the stored user_agent is the account's own:
// not blank and not a former default (explicitUserAgent). A value of another
// type counts as its own (the freeze leaves it alone).
func (m credMap) ownUserAgent() bool {
	v, ok := m.str("user_agent")
	return !ok || explicitUserAgent(strings.TrimSpace(v)) != ""
}

// empty reports whether string field k is absent, null or blank; a value of
// another type is not empty (the freeze leaves it alone).
func (m credMap) empty(k string) bool {
	v, ok := m.str(k)
	return ok && strings.TrimSpace(v) == ""
}
