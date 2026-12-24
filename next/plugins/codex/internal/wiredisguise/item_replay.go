package wiredisguise

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

func sanitizeReplayItem(d *jsonedit.Doc, item gjson.Result, ids TurnIdentity) bool {
	if strings.TrimSpace(item.Get("type").Str) == "reasoning" {
		return sanitizeReasoningReplayItem(d, item, ids)
	}
	idRes := item.Get("id")
	if !idRes.Exists() {
		return false
	}
	if ids.ForceSalted || idRes.Type != gjson.String || shouldStripReplayItemID(item, strings.TrimSpace(idRes.Str)) {
		d.Object(item).Delete("id")
	}
	return false
}

func sanitizeReasoningReplayItem(d *jsonedit.Doc, item gjson.Result, ids TurnIdentity) bool {
	obj := d.Object(item)
	hasValidEnc, hasForeignEnc := false, false
	var encHash string
	enc := item.Get("encrypted_content")
	if enc.Exists() && enc.Type != gjson.Null {
		if enc.Type == gjson.String {
			if trimmed := strings.TrimSpace(enc.Str); codexprim.IsValidOpenAIFernet(trimmed) {
				hasValidEnc = true
				encHash = codexprim.ShortSHA256Hex(trimmed, 16)
			} else {
				hasForeignEnc = true
			}
		} else {
			hasForeignEnc = true
		}
	}
	_, knownInCache := ids.ReasoningIDsByEncHash[encHash]
	untrustedEnc := (ids.ReasoningCacheChecked && encHash != "" && !knownInCache) ||
		(!ids.ReasoningCacheChecked && ids.ForceSalted)
	if untrustedEnc {
		hasValidEnc = false
	}
	if !hasValidEnc && (!enc.Exists() || enc.Type != gjson.Null) {
		obj.Set("encrypted_content", []byte("null"))
	}
	if untrustedEnc && isEmptyReasoningSummaryAndContent(item) {
		return true
	}
	wantID := ""
	if !untrustedEnc {
		wantID = resolveReasoningReplayID(item, hasValidEnc, hasForeignEnc, encHash, ids)
	}
	idRes := item.Get("id")
	switch {
	case wantID == "":
		if idRes.Exists() {
			obj.Delete("id")
		}
	case !idRes.Exists():
		obj.Set("id", []byte(strconv.Quote(wantID)))
	case idRes.Type != gjson.String || idRes.Str != wantID:
		d.Replace(idRes, []byte(strconv.Quote(wantID)))
	}
	if sum := item.Get("summary"); !sum.IsArray() {
		obj.Set("summary", []byte("[]"))
	}
	return false
}

func isEmptyReasoningSummaryAndContent(item gjson.Result) bool {
	if sum := item.Get("summary"); sum.IsArray() && len(sum.Array()) > 0 {
		return false
	}
	cnt := item.Get("content")
	if cnt.Type == gjson.String {
		return strings.TrimSpace(cnt.Str) == ""
	}
	if !cnt.IsArray() {
		return true
	}
	for _, part := range cnt.Array() {
		if part.Type == gjson.String && strings.TrimSpace(part.Str) != "" {
			return false
		}
		if part.IsObject() && strings.TrimSpace(part.Get("text").Str) != "" {
			return false
		}
	}
	return true
}

func resolveReasoningReplayID(item gjson.Result, hasValidEnc, hasForeignEnc bool, encHash string, ids TurnIdentity) string {
	if hasForeignEnc {
		return ""
	}
	if hasValidEnc {
		if ids.ReasoningCacheChecked {
			return ids.ReasoningIDsByEncHash[encHash]
		}
		if ids.ForceSalted {
			return ""
		}
		if idRes := item.Get("id"); idRes.Type == gjson.String {
			if rawID := strings.TrimSpace(idRes.Str); codexprim.IsValidOpenAIReasoningID(rawID) {
				return rawID
			}
		}
		return ""
	}
	if ids.ForceSalted {
		return ""
	}
	if idRes := item.Get("id"); idRes.Type == gjson.String {
		if rawID := strings.TrimSpace(idRes.Str); isValidReasoningItemID(rawID) {
			return rawID
		}
	}
	return ""
}

func isValidReasoningItemID(s string) bool {
	if !strings.HasPrefix(s, "rs_") || len(s) <= 3 || len(s) > maxResponsesItemIDLen {
		return false
	}
	for i := 3; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func shouldStripReplayItemID(item gjson.Result, id string) bool {
	if id == "" || len(id) > maxResponsesItemIDLen {
		return true
	}
	switch strings.TrimSpace(item.Get("type").Str) {
	case "", "message":
		return !strings.HasPrefix(id, "msg_")
	case "agent_message":
		return !strings.HasPrefix(id, "amsg_")
	case "reasoning":
		return true
	case "function_call", "tool_call", "local_shell_call", "mcp_tool_call":
		return !strings.HasPrefix(id, "fc_") && !strings.HasPrefix(id, "lsh_") && !strings.HasPrefix(id, "mtc_")
	case "function_call_output":
		return !strings.HasPrefix(id, "fco_") && !strings.HasPrefix(id, "fc_")
	case "custom_tool_call":
		return !strings.HasPrefix(id, "ctc_")
	case "custom_tool_call_output":
		return !strings.HasPrefix(id, "ctco_") && !strings.HasPrefix(id, "ctc_") && !strings.HasPrefix(id, "fc_")
	case "mcp_tool_call_output":
		return !strings.HasPrefix(id, "mtco_") && !strings.HasPrefix(id, "mtc_") && !strings.HasPrefix(id, "fc_")
	case "local_shell_call_output":
		return !strings.HasPrefix(id, "lsco_") && !strings.HasPrefix(id, "lsh_") && !strings.HasPrefix(id, "fc_")
	case "tool_search_call":
		return !strings.HasPrefix(id, "tsc_")
	case "tool_search_output":
		return !strings.HasPrefix(id, "tso_") && !strings.HasPrefix(id, "tsc_")
	case "web_search_call":
		return !strings.HasPrefix(id, "ws_")
	case "compaction", "compaction_summary", "context_compaction":
		return !strings.HasPrefix(id, "cmp_")
	case "image_generation_call":
		return !strings.HasPrefix(id, "ig_")
	default:
		return strings.HasPrefix(id, "item_fake_")
	}
}

func shouldStripNonPairCallID(item gjson.Result) bool {
	switch strings.TrimSpace(item.Get("type").Str) {
	case "", "message", "reasoning", "image_generation_call":
		return true
	default:
		return false
	}
}

func isGenuineOpenAICallID(cid string) bool {
	if !strings.HasPrefix(cid, "call_") || strings.HasPrefix(cid, "call_legacy_") || len(cid) <= len("call_") || len(cid) > maxResponsesItemIDLen {
		return false
	}
	for i := len("call_"); i < len(cid); i++ {
		c := cid[i]
		isAlphaNum := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func hasForeignToolCallIDPrefix(cid string) bool {
	lower := strings.ToLower(cid)
	return strings.HasPrefix(lower, "toolu_") || strings.HasPrefix(lower, "srvtoolu_") ||
		strings.HasPrefix(lower, "tooluse_") || strings.HasPrefix(lower, "call_legacy_") ||
		strings.HasPrefix(lower, "chatcmpl-tool-")
}

func saltedHistoricalCallID(rawCallID string, ids TurnIdentity) string {
	sum := sha256.Sum256([]byte(ids.Salt + ":" + strconv.FormatInt(ids.ApiKeyID, 10) + ":call_id:" + strings.TrimSpace(rawCallID)))
	return "call_" + hex.EncodeToString(sum[:12])
}

func collectMappableCallIDs(input gjson.Result, forceSalted bool) map[string]bool {
	var seenCalls, seenOutputs, out map[string]bool
	mark := func(cid string) {
		if out == nil {
			out = make(map[string]bool, 4)
		}
		out[cid] = true
	}
	inspect := func(item gjson.Result) {
		if !item.IsObject() || shouldStripNonPairCallID(item) {
			return
		}
		cidRes := item.Get("call_id")
		if cidRes.Type != gjson.String {
			return
		}
		cid := strings.TrimSpace(cidRes.Str)
		if cid == "" {
			return
		}
		if forceSalted {
			mark(cid)
			return
		}
		if isGenuineOpenAICallID(cid) {
			return
		}
		if hasForeignToolCallIDPrefix(cid) {
			mark(cid)
		}
		typ := strings.TrimSpace(item.Get("type").Str)
		if toolOutputItemPrefix(typ) != "" {
			if seenOutputs == nil {
				seenOutputs = make(map[string]bool, 4)
			}
			seenOutputs[cid] = true
			if seenCalls[cid] {
				mark(cid)
			}
			return
		}
		switch typ {
		case "function_call", "tool_call", "custom_tool_call", "local_shell_call", "mcp_tool_call", "tool_search_call":
			if seenCalls == nil {
				seenCalls = make(map[string]bool, 4)
			}
			seenCalls[cid] = true
			if seenOutputs[cid] {
				mark(cid)
			}
		}
	}
	if input.IsObject() {
		inspect(input)
	} else if input.IsArray() {
		input.ForEach(func(_, item gjson.Result) bool {
			inspect(item)
			return true
		})
	}
	return out
}
