package account

import (
	"strings"

	"github.com/tidwall/gjson"
)

func buildSubmittedRemotePatch(sub validatedSubmission, selfObj gjson.Result) map[string]any {
	remotePatch := make(map[string]any, 9)
	if _, hasInst := sub.rawCreds[installationIDField]; hasInst && sub.creds.InstallationID != "" {
		if !sameRemoteStringCI(selfObj, installationIDField, sub.creds.InstallationID) {
			remotePatch["installation_id"] = sub.creds.InstallationID
		}
	}
	applySubmittedIdentityPatch(remotePatch, sub, selfObj)
	if hasAnyMapKey(sub.rawSettings, knownAccountSettingKeys...) || hasAnyMapKey(sub.rawCreds, knownAccountSettingKeys...) {
		ov := ParseAccountOverride(sub.combinedAutoRaw)
		remotePatch["auto_reset_mode"] = ov.AutoResetMode
		remotePatch["auto_reset_threshold_dir"] = ov.OverrideThresholdDir
		if ov.OverrideDays != nil {
			remotePatch["auto_reset_days"] = *ov.OverrideDays
		} else {
			remotePatch["auto_reset_days"] = nil
		}
		remotePatch["auto_credits_mode"] = ov.AutoCreditsMode
	}
	return remotePatch
}

func applySubmittedIdentityPatch(dst map[string]any, sub validatedSubmission, selfObj gjson.Result) {
	hasAgentKeys := hasAnyMapKey(sub.rawCreds, "user_agent", "originator")
	_, hasPinKey := sub.rawCreds[pinUAVersionField]
	if !hasAgentKeys {
		if hasPinKey && shouldPushPinOnly(selfObj, sub.creds.PinUserAgentVersion) {
			dst[pinUAVersionField] = sub.creds.PinUserAgentVersion
		}
		return
	}
	if sub.creds.UserAgent != "" || sub.creds.Originator != "" {
		if sameRemoteDedicatedIdentity(selfObj, sub.creds, hasPinKey) {
			return
		}
		dst["user_agent"] = sub.creds.UserAgent
		dst["originator"] = sub.creds.Originator
		dst["pin_user_agent_version"] = sub.creds.PinUserAgentVersion
		return
	}
	if isRemoteIdentityAlreadyEmpty(selfObj) {
		return
	}
	dst["clear_client_identity"] = true
	dst["user_agent"] = ""
	dst["originator"] = ""
	dst["pin_user_agent_version"] = false
}

func sameRemoteStringCI(selfObj gjson.Result, field, want string) bool {
	v := selfObj.Get(field)
	return v.Exists() && v.Type == gjson.String && strings.EqualFold(strings.TrimSpace(v.Str), strings.TrimSpace(want))
}

func sameRemoteDedicatedIdentity(selfObj gjson.Result, creds Credentials, hasPinKey bool) bool {
	ua, orig := selfObj.Get("user_agent"), selfObj.Get("originator")
	if !ua.Exists() || !orig.Exists() {
		return false
	}
	if strings.TrimSpace(ua.Str) != creds.UserAgent || strings.TrimSpace(orig.Str) != creds.Originator {
		return false
	}
	return !hasPinKey || (selfObj.Get(pinUAVersionField).Exists() && selfObj.Get(pinUAVersionField).Bool() == creds.PinUserAgentVersion)
}

func isRemoteIdentityAlreadyEmpty(selfObj gjson.Result) bool {
	ua, orig := selfObj.Get("user_agent"), selfObj.Get("originator")
	return ua.Exists() && orig.Exists() && strings.TrimSpace(ua.Str) == "" && strings.TrimSpace(orig.Str) == "" && !selfObj.Get(pinUAVersionField).Bool()
}

func shouldPushPinOnly(selfObj gjson.Result, want bool) bool {
	if cur := selfObj.Get(pinUAVersionField); cur.Exists() {
		return cur.Bool() != want
	}
	return want
}

func hasAnyMapKey(m map[string]any, keys ...string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}
