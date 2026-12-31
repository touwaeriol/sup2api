package wiredisguise

import (
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

const maxResponsesItemIDLen = 64

func rewriteInputItemID(
	d *jsonedit.Doc,
	src []byte,
	item gjson.Result,
	idx int,
	ids TurnIdentity,
	mappableCallIDs map[string]bool,
	rect contentRectifyResult,
) (string, bool) {
	if !item.IsObject() {
		return "", false
	}
	if shouldStripNonPairCallID(item) {
		if item.Get("call_id").Exists() {
			d.Object(item).Delete("call_id")
		}
	} else if cidRes := item.Get("call_id"); cidRes.Type == gjson.String {
		if rawCID := strings.TrimSpace(cidRes.Str); rawCID != "" && mappableCallIDs[rawCID] {
			mappedCID := saltedHistoricalCallID(rawCID, ids)
			if cidRes.Str != mappedCID {
				d.Replace(cidRes, []byte(strconv.Quote(mappedCID)))
			}
		}
	}
	if !isClientAllocatedInputItem(item) {
		return "", sanitizeReplayItem(d, item, ids, rect)
	}
	if rect.strippedEncrypted && rect.hasContentParts && rect.finalContentLen == 0 {
		return "", true
	}
	normalizedToolsJSON := rect.normTools
	if item.Get("encrypted_content").Exists() {
		d.Object(item).Delete("encrypted_content")
	}
	if item.Get("encrypted_function_args").Exists() {
		d.Object(item).Delete("encrypted_function_args")
	}
	if strings.TrimSpace(item.Get("type").Str) == "configuration_update" {
		if item.Get("id").Exists() {
			d.Object(item).Delete("id")
		}
		return "", false
	}

	idRes := item.Get("id")
	if !idRes.Exists() || idRes.Type == gjson.Null {
		genID := defaultClientItemID(src, item, idx, ids, normalizedToolsJSON)
		if genID != "" {
			d.Object(item).Set("id", []byte(strconv.Quote(genID)))
		}
		return genID, false
	}
	if idRes.Type != gjson.String || strings.TrimSpace(idRes.Str) == "" {
		genID := defaultClientItemID(src, item, idx, ids, normalizedToolsJSON)
		if genID != "" {
			d.Replace(idRes, []byte(strconv.Quote(genID)))
		} else {
			d.Object(item).Delete("id")
		}
		return genID, false
	}

	rawID := strings.TrimSpace(idRes.Str)
	if prefix, uuidPart, ver, ok := matchOfficialClientItemID(item, rawID); ok {
		var newUUID string
		switch ver {
		case 5:
			newUUID = recomputeClientItemUUIDv5(prefix, uuidPart, item, ids, normalizedToolsJSON)
		case 7:
			newUUID = ResolveEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, uuidPart, 0, ids.NowMs, ids.ForceSalted)
			newUUID = applyItemUUIDv7Timestamp(newUUID, ids)
		case 4:
			newUUID = saltedUUIDv4(ids.Salt, ids.UserID, ids.ApiKeyID, "item", uuidPart)
		}
		if newUUID != "" {
			finalID := prefix + newUUID
			if idRes.Str != finalID {
				d.Replace(idRes, []byte(strconv.Quote(finalID)))
			}
			return finalID, false
		}
	}

	if mappedID := saltedNonStandardClientItemID(item, rawID, idx, ids); mappedID != "" {
		d.Replace(idRes, []byte(strconv.Quote(mappedID)))
		return mappedID, false
	}
	return rawID, false
}

func applyItemUUIDv7Timestamp(uuidStr string, ids TurnIdentity) string {
	if ids.plannedItemTsMs >= minPlausibleUUIDv7Ms {
		if rewritten, okRw := codexprim.RewriteUUIDv7Timestamp(uuidStr, ids.plannedItemTsMs); okRw {
			return rewritten
		}
		return uuidStr
	}
	return clampItemUUIDv7ToThread(uuidStr, ids)
}

func clampItemUUIDv7ToThread(uuidStr string, ids TurnIdentity) string {
	curTs, ok := codexprim.ExtractUUIDv7UnixMs(uuidStr)
	if !ok {
		return uuidStr
	}
	ceilingTs := effectiveItemCeilingMs(ids)
	if ceilingTs >= minPlausibleUUIDv7Ms && curTs > ceilingTs {
		if rewritten, okRw := codexprim.RewriteUUIDv7Timestamp(uuidStr, ceilingTs); okRw {
			return rewritten
		}
	}
	if ids.allowHistoricalTimestamps() && curTs >= minPlausibleUUIDv7Ms {
		return uuidStr
	}
	thrTs, okThr := codexprim.ExtractUUIDv7UnixMs(ids.ThreadID)
	if !okThr || thrTs < minPlausibleUUIDv7Ms {
		return uuidStr
	}
	effFloor := thrTs
	if ceilingTs >= minPlausibleUUIDv7Ms && effFloor > ceilingTs {
		effFloor = max(minPlausibleUUIDv7Ms, ceilingTs-500)
	}
	if curTs >= effFloor {
		return uuidStr
	}
	target := effFloor + 1
	if ceilingTs >= effFloor && target > ceilingTs {
		target = effFloor
	}
	if rewritten, okRw := codexprim.RewriteUUIDv7Timestamp(uuidStr, target); okRw {
		return rewritten
	}
	return uuidStr
}

func toolOutputItemPrefix(itemType string) string {
	switch itemType {
	case "function_call_output":
		return "fco_"
	case "custom_tool_call_output":
		return "ctco_"
	case "mcp_tool_call_output":
		return "mtco_"
	case "local_shell_call_output":
		return "lsco_"
	case "tool_search_output":
		return "tso_"
	default:
		return ""
	}
}

// splitClientItemID splits client-allocated item ID prefixes (dead unreachable "cu_" omitted per [P2] F-4).
func splitClientItemID(raw string) (prefix, uuidPart string, ok bool) {
	for _, p := range []string{"msg_input_", "msg_", "at_", "ctco_", "mtco_", "lsco_", "fco_", "tso_"} {
		if strings.HasPrefix(raw, p) {
			return p, raw[len(p):], true
		}
	}
	return "", "", false
}

func defaultClientItemID(src []byte, item gjson.Result, idx int, ids TurnIdentity, normalizedToolsJSON []byte) string {
	typ := item.Get("type").Str
	if pfx := toolOutputItemPrefix(typ); pfx != "" {
		seed := pfx + strconv.Itoa(idx) + ":" + item.Get("call_id").Str + ":" + bodyDigestSeed(sliceOfResult(src, item))
		return pfx + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, seed, threadItemTimestampMs(ids, idx), ids.NowMs)
	}
	switch typ {
	case "additional_tools":
		toolsRaw := normalizedToolsJSON
		if len(toolsRaw) == 0 {
			toolsRaw = compactOrRawJSON([]byte(item.Get("tools").Raw))
		}
		return "at_" + ThreadContentUUIDv5(ids.ThreadID, toolsRaw)
	case "", "message":
		switch item.Get("role").Str {
		case "developer", "system":
			seed := "msg_dev:" + strconv.Itoa(idx) + ":" + bodyDigestSeed(sliceOfResult(src, item))
			return "msg_" + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, seed, threadItemTimestampMs(ids, idx), ids.NowMs)
		case "user":
			seed := "msg_user:" + strconv.Itoa(idx) + ":" + bodyDigestSeed(sliceOfResult(src, item))
			return "msg_" + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, seed, threadItemTimestampMs(ids, idx), ids.NowMs)
		}
	}
	return ""
}

func isClientAllocatedInputItem(item gjson.Result) bool {
	if enc := item.Get("encrypted_content"); enc.Exists() && enc.Type != gjson.Null {
		return false
	}
	if encArgs := item.Get("encrypted_function_args"); encArgs.Exists() && encArgs.Type != gjson.Null {
		return false
	}
	typ := item.Get("type").Str
	if toolOutputItemPrefix(typ) != "" {
		return true
	}
	switch typ {
	case "additional_tools", "configuration_update":
		return true
	case "", "message":
		switch item.Get("role").Str {
		case "user", "developer", "system":
			return true
		}
	}
	return false
}

func recomputeClientItemUUIDv5(prefix, uuidPart string, item gjson.Result, ids TurnIdentity, normalizedToolsJSON []byte) string {
	switch prefix {
	case "msg_":
		if txt := extractMessageInputText(item.Get("content")); txt != "" {
			return ThreadContentUUIDv5(ids.ThreadID, []byte(txt))
		}
	case "at_":
		if len(normalizedToolsJSON) > 0 {
			return ThreadContentUUIDv5(ids.ThreadID, normalizedToolsJSON)
		}
		if toolsRes := item.Get("tools"); toolsRes.Exists() {
			return ThreadContentUUIDv5(ids.ThreadID, compactOrRawJSON([]byte(toolsRes.Raw)))
		}
	}
	return saltedUUIDv5(ids.Salt, ids.UserID, ids.ApiKeyID, uuidPart)
}

func extractMessageInputText(content gjson.Result) string {
	if content.Type == gjson.String {
		return content.Str
	}
	if !content.IsArray() {
		return ""
	}
	var sb strings.Builder
	content.ForEach(func(_, part gjson.Result) bool {
		if t := part.Get("text"); t.Type == gjson.String {
			sb.WriteString(t.Str)
		}
		return true
	})
	return sb.String()
}

func matchOfficialClientItemID(item gjson.Result, raw string) (prefix, uuidPart string, ver byte, ok bool) {
	p, rest, matched := splitClientItemID(raw)
	if !matched {
		return "", "", 0, false
	}
	_, v, validUUID := codexprim.ParseUUIDBytes(rest)
	if !validUUID || (v != 4 && v != 5 && v != 7) {
		return "", "", 0, false
	}
	typ := item.Get("type").Str
	if wantPfx := toolOutputItemPrefix(typ); wantPfx != "" {
		return p, rest, v, p == wantPfx
	}
	switch typ {
	case "additional_tools":
		return p, rest, v, p == "at_"
	case "", "message":
		switch item.Get("role").Str {
		case "developer", "system":
			return p, rest, v, p == "msg_"
		case "user":
			return p, rest, v, p == "msg_input_" || p == "msg_"
		}
	}
	return "", "", 0, false
}

func saltedNonStandardClientItemID(item gjson.Result, rawID string, idx int, ids TurnIdentity) string {
	typ := item.Get("type").Str
	itemTs := threadItemTimestampMs(ids, idx)
	if pfx := toolOutputItemPrefix(typ); pfx != "" {
		return pfx + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, pfx+"id:"+rawID, itemTs, ids.NowMs)
	}
	switch typ {
	case "additional_tools":
		return "at_" + saltedUUIDv5(ids.Salt, ids.UserID, ids.ApiKeyID, "at_id:"+rawID)
	case "", "message":
		switch item.Get("role").Str {
		case "developer", "system":
			return "msg_" + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, "msg_dev_id:"+rawID, itemTs, ids.NowMs)
		case "user":
			return "msg_" + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, "msg_user_id:"+rawID, itemTs, ids.NowMs)
		}
	}
	return ""
}
