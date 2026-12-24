package clientsim

import (
	"bytes"
	"cmp"
	"encoding/json"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/account"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/bgtelemetry"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/simstate"
	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/wiredisguise"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

const (
	defaultLinuxEnvContextMarker   = "<environment_context>"
	defaultLinuxEnvContextItemJSON = `{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/home/user</cwd>\n  <shell>bash</shell>\n</environment_context>"}]}`
)

func testInputWithDefaultLinuxEnvContext(prompt string) json.RawMessage {
	userArr := wiredisguise.UserMessageJSON(prompt)
	if len(userArr) < 2 || userArr[0] != '[' {
		return json.RawMessage(userArr)
	}
	out := make([]byte, 0, len(defaultLinuxEnvContextItemJSON)+len(userArr)+1)
	out = append(out, '[')
	out = append(out, defaultLinuxEnvContextItemJSON...)
	out = append(out, ',')
	out = append(out, userArr[1:]...)
	return json.RawMessage(out)
}

func injectDefaultLinuxEnvContextIfBareProbe(rawBody []byte) []byte {
	if len(rawBody) == 0 || bytes.Contains(rawBody, []byte(defaultLinuxEnvContextMarker)) {
		return rawBody
	}
	d, err := jsonedit.Parse(rawBody)
	if err != nil || !d.Root().IsObject() {
		return rawBody
	}
	root := d.Root()
	if strings.Contains(root.Get("instructions").Str, defaultLinuxEnvContextMarker) {
		return rawBody
	}
	inField := root.Get("input")
	if !inField.Exists() {
		return rawBody
	}
	switch {
	case inField.Type == gjson.String:
		if strings.TrimSpace(inField.Str) == "" || strings.Contains(inField.Str, defaultLinuxEnvContextMarker) {
			return rawBody
		}
		d.Replace(inField, testInputWithDefaultLinuxEnvContext(inField.Str))
		if out, err := d.Bytes(); err == nil {
			return out
		}
		return rawBody
	case inField.IsArray():
		items := inField.Array()
		if len(items) != 1 || !isBareSingleUserPromptWithoutEnv(items[0]) {
			return rawBody
		}
		rawItem := strings.TrimSpace(items[0].Raw)
		spliced := make([]byte, 0, len(defaultLinuxEnvContextItemJSON)+len(rawItem)+3)
		spliced = append(spliced, '[')
		spliced = append(spliced, defaultLinuxEnvContextItemJSON...)
		spliced = append(spliced, ',')
		spliced = append(spliced, rawItem...)
		spliced = append(spliced, ']')
		d.Replace(inField, spliced)
		if out, err := d.Bytes(); err == nil {
			return out
		}
		return rawBody
	default:
		return rawBody
	}
}

func isBareSingleUserPromptWithoutEnv(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	if (typ != "" && typ != "message") || strings.TrimSpace(item.Get("role").Str) != "user" {
		return false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return strings.TrimSpace(content.Str) != "" && !strings.Contains(content.Str, defaultLinuxEnvContextMarker)
	}
	if !content.IsArray() {
		return false
	}
	hasText := false
	for _, part := range content.Array() {
		if t := part.Get("text"); t.Type == gjson.String {
			if strings.Contains(t.Str, defaultLinuxEnvContextMarker) {
				return false
			}
			if strings.TrimSpace(t.Str) != "" {
				hasText = true
			}
		}
	}
	return hasText
}

func buildPrepareInput(
	req UpstreamInput,
	accountID int64,
	settings *persona.Settings,
	agent persona.Agent,
	env wiredisguise.InboundEnvelope,
	ids wiredisguise.TurnIdentity,
	logicalThr, wsPendingKey, targetURL string,
	inboundHeaders map[string]string,
	telemetryOn, forceSalted bool,
	nowMs int64,
) bgtelemetry.PrepareInput {
	sSize, sTTL := settings.SessionPoolValues()
	tSize, tTTL := settings.TurnPoolValues()
	rawClientThr, hasRawClientThrV7 := wiredisguise.CanonicalUUIDv7At(ids.RawClientThreadID, nowMs)
	if !hasRawClientThrV7 {
		rawClientThr = ""
	}
	_, hasRawClientTurnV7 := wiredisguise.CanonicalUUIDv7At(env.ClientTurn, nowMs)
	threadOnlyPrev := env.WebSocket && env.HasActiveUserTurn && !env.IsToolContinuation && env.PreviousResponseID != ""
	acctClaim, plan := resolveClaimsWithJWTFallback(req.Credentials)
	var acctType string
	if req.Account != nil {
		acctType = req.Account.GetType()
	}

	return bgtelemetry.PrepareInput{
		PrepareInput: simstate.PrepareInput{
			AccountID:             accountID,
			IsProbe:               env.IsProbe,
			SessionPoolSize:       sSize,
			TurnPoolSize:          tSize,
			TurnTTLMinutes:        tTTL,
			SynthesizedThreadUUID: !hasRawClientThrV7,
			SynthesizedTurnUUID:   !hasRawClientTurnV7,
			PreferBorrow:          !env.IsProbe && env.PreferBorrow,
			LogicalThreadID:       logicalThr,
			ClientOwnerKey:        env.ClientOwnerKey,
			RawClientThreadUUID:   rawClientThr,
			RawClientParentUUID:   env.RawClientParentUUID,
			RawClientForkedUUID:   env.RawClientForkedUUID,
			RawClientTurnID:       env.ClientTurn,
			TurnID:                ids.TurnID,
			RootTurnID:            ids.SaltedRootTurn,
			ParentThreadID:        ids.SaltedParentThread,
			ParentTurnID:          ids.SaltedParentTurn,
			ActiveTurnAnchor:      env.ActiveTurnSeed,
			IsToolContinuation:    env.IsToolContinuation,
			IsSubagent:            ids.Subagent != "" || ids.SaltedParentThread != "" || ids.SaltedParentTurn != "",
			WindowNumber:          ids.WindowNumber,
			RequestKind:           env.RequestKind,
			ThreadSource:          env.ThreadSource,
			PrepareTurnContext: simstate.PrepareTurnContext{
				ProxyURL:                  FormatAccountProxyURL(req.Account),
				TelemetryEnabled:          telemetryOn,
				SessionTTLMinutes:         sTTL,
				ThreadOnlyPrev:            threadOnlyPrev,
				LogicalSessionID:          cmp.Or(ids.HeaderSessionID, ids.SessionID),
				IsPrewarm:                 env.IsPrewarm,
				WebSocket:                 env.WebSocket,
				WSPendingKey:              wsPendingKey,
				HistoryInit:               env.HistoryInit,
				ToolOutputs:               env.ToolOutputs,
				PreviousResponseID:        wsOnlyString(env.WebSocket, env.PreviousResponseID),
				Model:                     env.Model,
				ReasoningEffort:           env.ReasoningEffort,
				ReasoningSummary:          env.ReasoningSummary,
				ServiceTier:               env.ServiceTier,
				Subagent:                  ids.Subagent,
				UserTurnDigests:           env.UserTurnDigests,
				PresentReasoningEncHashes: env.PresentReasoningEncHashes,
				TargetURL:                 targetURL,
				ExistingCookie:            lookupHeaderCI(inboundHeaders, wiredisguise.CookieHeader),
				ForceSalted:               forceSalted,
				OwnerPrechecked:           true,
			},
		},
		TurnAuthInput: bgtelemetry.TurnAuthInput{
			AccountType:      acctType,
			AccessToken:      req.Credentials.AccessToken,
			ChatGPTAccountID: acctClaim,
			InstallationID:   ids.InstallationID,
			PlanType:         plan,
			FedRAMP:          account.IsFedRAMP(req.Credentials.IDToken),
			UserAgent:        agent.UserAgent,
			Originator:       agent.Originator,
		},
	}
}

func wsOnlyString(ws bool, v string) string {
	if !ws {
		return ""
	}
	return strings.TrimSpace(v)
}

func splitPooledSessionID(raw string) (bareUUID, headerVal string) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", ""
	}
	if pfx, bare := codexprim.SplitPrefixedSessionKey(trimmed); pfx != "" {
		return bare, pfx + ":" + bare
	}
	return trimmed, trimmed
}

func lookupHeaderCI(headers map[string]string, name string) string {
	if len(headers) == 0 {
		return ""
	}
	if v, ok := headers[name]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range headers {
		if strings.EqualFold(k, name) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func resolveClaimsWithJWTFallback(c account.Credentials) (chatGPTAccountID, planType string) {
	acctClaim := strings.TrimSpace(c.ChatGPTAccountID)
	plan := codexprim.NormalizePlanType(c.PlanType)
	if acctClaim == "" || plan == "" {
		parsed := account.ParseJWTIdentity(c.IDToken, c.AccessToken)
		acctClaim = cmp.Or(acctClaim, parsed.AccountID)
		plan = cmp.Or(plan, parsed.PlanType)
	}
	return acctClaim, plan
}

func accountUpdateInvalidatesAuth(changed []string) bool {
	return slices.ContainsFunc(changed, func(f string) bool {
		switch f {
		case "credentials", "proxy_id", "proxy_url", "schedulable", "settings", "status":
			return true
		}
		return strings.HasPrefix(f, "proxy.") && f != "proxy.real_ip"
	})
}
