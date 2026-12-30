package engine

import (
	"cmp"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/persona"
)

// NewAccountIdentity returns the client identity to store with a new account that was given none: an official Linux
// CLI chosen deterministically by installationID, or nothing when the hub settings name an identity for such accounts.
// Unconfigured existing accounts likewise derive DefaultLinuxClientIdentity from their installationID at resolution time.
func (e *Engine) NewAccountIdentity(installationID string) (originator, userAgent string) {
	s := e.Settings()
	if strings.TrimSpace(s.UserAgent) != "" || strings.TrimSpace(s.Originator) != "" {
		return "", ""
	}
	return persona.DefaultLinuxClientIdentity(installationID)
}

func (in OAuthStartInput) targetsExistingAccount() bool {
	return in.AccountID > 0 || in.AccountAPIKey != ""
}

func (in OAuthStartInput) namesIdentity() bool { return in.UserAgent != "" || in.Originator != "" }

// assignNewAccountIdentity gives the login of a new account the identity the account will be stored with, so that its
// first request already carries it. It reports whether it did.
func (e *Engine) assignNewAccountIdentity(in *OAuthStartInput) bool {
	if in.targetsExistingAccount() || in.namesIdentity() {
		return false
	}
	installationID := cmp.Or(in.InstallationID, codexprim.NewUUIDv4())
	originator, userAgent := e.NewAccountIdentity(installationID)
	if userAgent == "" {
		return false
	}
	in.InstallationID, in.Originator, in.UserAgent, in.PinUserAgentVersion = installationID, originator, userAgent, false
	return true
}

// resumeOAuthInput completes the input of a later login step with what the session was started with. An identity that
// was only assigned (assigned) gives way to one named now, and never reaches an existing account.
func (e *Engine) resumeOAuthInput(in, started OAuthStartInput, assigned bool) OAuthStartInput {
	in = mergeOAuthInputMeta(in)
	if assigned && (in.targetsExistingAccount() || in.namesIdentity()) {
		started.UserAgent, started.Originator = "", ""
	}
	if assigned && in.targetsExistingAccount() {
		started.InstallationID = ""
	}
	merged := mergeOAuthInputMeta(OAuthStartInput{
		ProxyURL:            cmp.Or(in.ProxyURL, started.ProxyURL),
		ClearProxy:          in.ClearProxy || started.ClearProxy,
		AccountID:           cmp.Or(in.AccountID, started.AccountID),
		AccountAPIKey:       cmp.Or(in.AccountAPIKey, started.AccountAPIKey),
		InstallationID:      cmp.Or(in.InstallationID, started.InstallationID),
		UserAgent:           cmp.Or(in.UserAgent, started.UserAgent),
		Originator:          cmp.Or(in.Originator, started.Originator),
		PinUserAgentVersion: in.PinUserAgentVersion || started.PinUserAgentVersion,
	})
	e.assignNewAccountIdentity(&merged)
	return merged
}
