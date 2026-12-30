package account

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/persona"
	pluginv1 "github.com/Sub2API-Devs/sup2api/next/sdk/gen/pluginv1"
	subhubclient "github.com/Sub2API-Devs/sup2api/next/subhub-client"
)

// ValidateAndPushCredentials validates submitted account credentials & settings, pushes any
// explicitly submitted remote-owned fields (installation_id, client identity, automation overrides)
// synchronously to codex-hub when configured, and strips local DB storage down to thin binding
// ({"account_api_key","remote_account_id"} and "{}").
func (s *Service) ValidateAndPushCredentials(
	ctx context.Context,
	in *pluginv1.ValidateCredentialsRequest,
) *pluginv1.ValidateCredentialsResponse {
	parsed, bad := validateSubmittedCredentialsAndSettings(in)
	if bad != nil {
		return bad
	}

	effRemoteID, syncBad := s.syncSubmittedCredentialsWithHub(ctx, parsed)
	if syncBad != nil {
		return syncBad
	}

	out := &pluginv1.ValidateCredentialsResponse{}
	if normCreds := buildThinNormalizedCredentialsJSON(parsed.rawCreds, parsed.creds.AccountAPIKey, effRemoteID); normCreds != "" {
		out.NormalizedCredentialsJson = normCreds
	}
	trimmedSettings := strings.TrimSpace(in.GetSettingsJson())
	if trimmedSettings != "" && trimmedSettings != "{}" {
		out.NormalizedSettingsJson = "{}"
	}
	return out
}

type validatedSubmission struct {
	rawCreds        map[string]any
	rawSettings     map[string]any
	combinedAutoRaw string
	creds           Credentials
}

func (s *Service) syncSubmittedCredentialsWithHub(
	ctx context.Context,
	parsed validatedSubmission,
) (int64, *pluginv1.ValidateCredentialsResponse) {
	effRemoteID := parsed.creds.RemoteAccountID
	if s == nil || s.host() == nil {
		return effRemoteID, nil
	}
	hubBase, err := persona.NormalizeBaseURL(s.settings().HubBaseURL)
	if err != nil || hubBase == "" {
		return effRemoteID, nil
	}
	hubKey := subhubclient.CleanSecret(s.settings().HubAPIKey)
	acctKey := subhubclient.CleanSecret(parsed.creds.AccountAPIKey)
	var selfObj gjson.Result
	if acctKey != "" {
		selfID, remoteAcc, selfBad := s.verifySubmittedAccountKeySelf(ctx, hubBase, hubKey, acctKey, effRemoteID)
		if selfBad != nil {
			return 0, selfBad
		}
		if selfID > 0 {
			effRemoteID = selfID
		}
		selfObj = remoteAcc
	}
	remotePatch := buildSubmittedRemotePatch(parsed, selfObj)
	if len(remotePatch) == 0 {
		return effRemoteID, nil
	}
	resolvedID, pushBad := s.pushCredentialsPatchToHub(ctx, hubBase, hubKey, effRemoteID, acctKey, remotePatch)
	if pushBad != nil {
		return 0, pushBad
	}
	if resolvedID > 0 {
		effRemoteID = resolvedID
	}
	s.invalidatePolicySync()
	return effRemoteID, nil
}

func (s *Service) verifySubmittedAccountKeySelf(
	ctx context.Context,
	hubBase, hubKey, acctKey string,
	submittedRemoteID int64,
) (int64, gjson.Result, *pluginv1.ValidateCredentialsResponse) {
	pctx, cancel := context.WithTimeout(ctx, settingsPushTimeout)
	defer cancel()

	r, err := s.fetchHubJSON(pctx, http.MethodGet, hubBase+subhubclient.HubAccountSelfPath, acctKey, nil)
	if err == nil && r != nil && r.GetStatus() == http.StatusNotFound {
		r, err = s.fetchHubJSON(pctx, http.MethodGet, hubBase+subhubclient.HubAccountInfoPath, acctKey, nil)
	}
	if !hubSucceeded(r, err) {
		errCode := "hub_sync_failed"
		if r != nil && (r.GetStatus() == http.StatusUnauthorized || r.GetStatus() == http.StatusForbidden) {
			errCode = "invalid_account_key"
		}
		return 0, gjson.Result{}, invalidCredField("account_api_key", errCode, describeHubFailure(r, err, hubKey, acctKey))
	}
	data := hubData(r.GetBody())
	accObj := unwrapHubAccountObject(r.GetBody())
	selfID := max(cmp.Or(data.Get("account_id").Int(), data.Get("id").Int(), accObj.Get("account_id").Int(), accObj.Get("id").Int()), 0)
	if submittedRemoteID > 0 && selfID > 0 && submittedRemoteID != selfID {
		return 0, gjson.Result{}, invalidCredField(
			remoteAccountIDField,
			"account_mismatch",
			"remote_account_id does not match account_api_key / remote_account_id 与 account_api_key 不匹配",
		)
	}
	return cmp.Or(selfID, submittedRemoteID), accObj, nil
}

func (s *Service) pushCredentialsPatchToHub(
	ctx context.Context,
	hubBase, hubKey string,
	remoteID int64,
	acctKey string,
	patch map[string]any,
) (int64, *pluginv1.ValidateCredentialsResponse) {
	pctx, cancel := context.WithTimeout(ctx, settingsPushTimeout)
	defer cancel()

	if remoteID > 0 && hubKey != "" {
		urlStr := hubBase + subhubclient.HubAccountsPrefix + strconv.FormatInt(remoteID, 10)
		r, err := s.sendHub(pctx, subhubclient.Request{
			Method: http.MethodPatch, URL: urlStr, Bearer: hubKey,
			Headers: subhubclient.VerifyKeyHashHeaders(persona.HubIdentity, acctKey, ""), Payload: patch,
		})
		if hubSucceeded(r, err) {
			data := hubData(r.GetBody())
			return max(cmp.Or(data.Get("account_id").Int(), data.Get("id").Int(), remoteID), 0), nil
		}
		if err == nil && r != nil && r.GetStatus() == http.StatusConflict {
			return 0, invalidCredField(
				remoteAccountIDField,
				"account_key_mismatch",
				"remote_account_id does not match account_api_key / remote_account_id 与 account_api_key 不匹配",
			)
		}
		if err != nil || r == nil || r.GetStatus() != http.StatusNotFound || acctKey == "" {
			return 0, invalidCredField("account_api_key", "hub_sync_failed", describeHubFailure(r, err, hubKey, acctKey))
		}
	}
	if acctKey == "" {
		return 0, invalidCredField(
			"account_api_key",
			"hub_sync_failed",
			"cannot sync account settings to Codex Hub without account_api_key or management API key / 缺少单号密钥或管理密钥，无法向 Codex Hub 同步账号配置",
		)
	}
	r, err := s.fetchHubJSON(pctx, http.MethodPatch, hubBase+subhubclient.HubAccountSelfPath, acctKey, patch)
	if !hubSucceeded(r, err) {
		return 0, invalidCredField("account_api_key", "hub_sync_failed", describeHubFailure(r, err, hubKey, acctKey))
	}
	data := hubData(r.GetBody())
	return max(cmp.Or(data.Get("account_id").Int(), data.Get("id").Int(), remoteID), 0), nil
}

func (s *Service) invalidatePolicySync() {
	if s == nil {
		return
	}
	s.policyMu.Lock()
	s.policiesSyncedUntil = time.Time{}
	s.policyMu.Unlock()
}

func buildThinNormalizedCredentialsJSON(rawCreds map[string]any, accountAPIKey string, effRemoteID int64) string {
	wantLen := 1
	if effRemoteID > 0 {
		wantLen = 2
	}
	alreadyThin := len(rawCreds) == wantLen && exactRawString(rawCreds, "account_api_key", accountAPIKey)
	if alreadyThin && effRemoteID > 0 {
		alreadyThin = exactRawInt64(rawCreds, remoteAccountIDField, effRemoteID)
	}
	if alreadyThin {
		return ""
	}
	thin := map[string]any{
		"account_api_key": accountAPIKey,
	}
	if effRemoteID > 0 {
		thin[remoteAccountIDField] = effRemoteID
	}
	b, _ := json.Marshal(thin)
	return string(b)
}

func exactRawString(m map[string]any, key, want string) bool {
	s, ok := m[key].(string)
	return ok && s == want
}

func exactRawInt64(m map[string]any, key string, want int64) bool {
	f, ok := m[key].(float64)
	return ok && float64(want) == f
}

func validateSubmittedCredentialsAndSettings(
	in *pluginv1.ValidateCredentialsRequest,
) (validatedSubmission, *pluginv1.ValidateCredentialsResponse) {
	typ := in.GetAccountType()
	if !KnownAccountType(typ) {
		return validatedSubmission{}, invalidCredField("account_type", "unsupported", "unsupported account type "+strconv.Quote(typ)+" / 不支持的账号类型")
	}
	var rawCreds map[string]any
	if err := json.Unmarshal([]byte(orEmptyObject(in.GetCredentialsJson())), &rawCreds); err != nil || rawCreds == nil {
		return validatedSubmission{}, invalidCredField("account_api_key", "invalid", "credentials must be a JSON object / 凭证必须是 JSON 对象")
	}
	rawSettings, combinedAutoRaw, badSettings := extractAndValidateAutomationFields(rawCreds, in.GetSettingsJson())
	if badSettings != nil {
		return validatedSubmission{}, badSettings
	}

	m := make(credMap, len(rawCreds))
	maps.Copy(m, rawCreds)
	for _, ak := range knownAccountSettingKeys {
		delete(m, ak)
	}
	_ = m.migrateLegacyCredentialFields()
	for k := range m {
		if !slices.Contains(knownCredentialKeys, k) {
			return validatedSubmission{}, invalidCredField(k, "unknown", k+" is not a known credential field / "+k+" 不是可识别的凭证字段")
		}
	}
	_ = m.trimStrings()
	if bad := m.checkStrings(); bad != nil {
		return validatedSubmission{}, bad
	}
	if _, bad := m.checkAndNormalizePinField(); bad != nil {
		return validatedSubmission{}, bad
	}
	if _, bad := m.normalizeNumericAndTimestampFields(); bad != nil {
		return validatedSubmission{}, bad
	}
	_ = m.normalizeInstallationIDField()
	_ = m.normalizePlanField()
	_ = m.normalizeSubscriptionField()

	canonBytes, _ := json.Marshal(m)
	creds, _ := ParseCredentials(string(canonBytes))
	return validatedSubmission{
		rawCreds:        rawCreds,
		rawSettings:     rawSettings,
		combinedAutoRaw: combinedAutoRaw,
		creds:           creds,
	}, nil
}

func extractAndValidateAutomationFields(
	rawCreds map[string]any,
	settingsJSON string,
) (map[string]any, string, *pluginv1.ValidateCredentialsResponse) {
	if _, bad := ValidateAccountSettings(settingsJSON); bad != nil {
		return nil, "", bad
	}
	var rawSettings map[string]any
	if strings.TrimSpace(settingsJSON) != "" {
		_ = json.Unmarshal([]byte(settingsJSON), &rawSettings)
	}
	merged := make(map[string]any, 4)
	hasCredAuto := false
	for _, k := range knownAccountSettingKeys {
		if v, ok := rawCreds[k]; ok {
			merged[k] = v
			hasCredAuto = true
		}
	}
	maps.Copy(merged, rawSettings)
	if !hasCredAuto {
		return rawSettings, settingsJSON, nil
	}
	mergedBytes, _ := json.Marshal(merged)
	mergedRaw := string(mergedBytes)
	if _, bad := ValidateAccountSettings(mergedRaw); bad != nil {
		return nil, "", bad
	}
	return rawSettings, mergedRaw, nil
}
