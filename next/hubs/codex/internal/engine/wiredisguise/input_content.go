package wiredisguise

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// rawTextMessageItemWithID serializes "type":"message" BEFORE "id" ([P2] F-6).
func rawTextMessageItemWithID(
	role string,
	rawJSONString []byte,
	decodedText, itemID, effTurnID string,
	itemTsMs int64,
	responsesLite bool,
) []byte {
	var ptRaw []byte
	if role == "developer" || role == "system" {
		ptRaw = buildDeveloperTextPassthroughJSON(decodedText, effTurnID, itemTsMs, responsesLite)
	} else {
		k, m := classifyUserTextKindAndMeta(decodedText)
		var metas []json.RawMessage
		if responsesLite {
			metas = []json.RawMessage{m}
		}
		ptRaw = marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, []string{k}, metas, responsesLite)
	}
	prefix := `{"type":"message","id":` + strconv.Quote(itemID) + `,"role":` + strconv.Quote(role) + `,"content":[{"type":"input_text","text":`
	const mid = `}],"internal_chat_message_metadata_passthrough":`
	out := make([]byte, 0, len(prefix)+len(rawJSONString)+len(mid)+len(ptRaw)+1)
	out = append(out, prefix...)
	out = append(out, rawJSONString...)
	out = append(out, mid...)
	out = append(out, ptRaw...)
	out = append(out, '}')
	return out
}

func expandEasyInputMessageAndSanitizeContent(
	d *jsonedit.Doc,
	src []byte,
	item gjson.Result,
	ids TurnIdentity,
	responsesLite, emulateClient bool,
	profile ModelProfile,
) contentRectifyResult {
	var out contentRectifyResult
	if !item.IsObject() {
		return out
	}
	if emulateClient && item.Get("prompt_cache_breakpoint").Exists() {
		d.Object(item).Delete("prompt_cache_breakpoint")
	}
	if emulateClient && item.Get("cache_control").Exists() {
		d.Object(item).Delete("cache_control")
	}
	typField := item.Get("type")
	typ := strings.TrimSpace(typField.Str)
	roleField := item.Get("role")
	if emulateClient && (!typField.Exists() || typField.Type == gjson.Null || typ == "") &&
		roleField.Type == gjson.String && strings.TrimSpace(roleField.Str) != "" {
		d.Object(item).Set("type", []byte(`"message"`))
	}
	if typ == "" || typ == "message" || typ == "agent_message" {
		content := item.Get("content")
		if typ != "agent_message" && emulateClient && content.Type == gjson.String {
			partType := "input_text"
			if roleField.Str == "assistant" {
				partType = "output_text"
			}
			rawStr := sliceOfResult(src, content)
			expanded := make([]byte, 0, len(rawStr)+28)
			expanded = append(expanded, `[{"type":"`...)
			expanded = append(expanded, partType...)
			expanded = append(expanded, `","text":`...)
			expanded = append(expanded, rawStr...)
			expanded = append(expanded, `}]`...)
			d.Replace(content, expanded)
			return contentRectifyResult{preContentLen: 1, finalContentLen: 1, hasContentParts: true}
		}
		if content.Type == gjson.String {
			return contentRectifyResult{preContentLen: 1, finalContentLen: 1, hasContentParts: true}
		}
		if content.IsArray() {
			res := rectifyPartArray(d, src, content, ids, responsesLite, emulateClient, profile, []byte("[]"))
			return contentRectifyResult{
				removedContentIdxs: res.removedIdxs,
				preContentLen:      res.preLen,
				finalContentLen:    res.finalLen,
				hasContentParts:    true,
				strippedEncrypted:  res.strippedUntrusted,
			}
		}
		return out
	}
	if isToolOutputItemType(typ) {
		out.strippedEncrypted = rectifyToolOutputItem(d, src, item, ids, responsesLite, emulateClient, profile)
		return out
	}
	if typ == "additional_tools" {
		if toolsArr := item.Get("tools"); toolsArr.IsArray() {
			if normTools, ok := normalizeAdditionalToolsSpecs(src, toolsArr, responsesLite); ok {
				d.Replace(toolsArr, normTools)
				out.normTools = normTools
			}
		}
	}
	return out
}

func rewriteInputElement(
	d *jsonedit.Doc,
	src []byte,
	item gjson.Result,
	idx int,
	effTurnID string,
	ids TurnIdentity,
	allowCustomBase, responsesLite, emulateClient bool,
	profile ModelProfile,
	mappableCallIDs map[string]bool,
) bool {
	if role := item.Get("role"); role.Type == gjson.String && role.Str == "system" {
		d.Replace(role, []byte(`"developer"`))
	}
	rect := expandEasyInputMessageAndSanitizeContent(d, src, item, ids, responsesLite, emulateClient, profile)
	finalID, dropItem := rewriteInputItemID(d, src, item, idx, ids, mappableCallIDs, rect)
	if dropItem {
		return true
	}
	rewriteInputPassthrough(d, item, idx, finalID, effTurnID, ids, allowCustomBase, responsesLite, mappableCallIDs, rect)
	return false
}

func rewriteOneInputObject(
	elemSlice []byte,
	idx int,
	effTurnID string,
	ids TurnIdentity,
	scrubNowMs int64,
	scrubEnvContext, allowCustomBase, responsesLite, emulateClient bool,
	profile ModelProfile,
	mappableCallIDs map[string]bool,
) []byte {
	workSlice := elemSlice
	if scrubEnvContext {
		workSlice = scrubMessageEnvContext(elemSlice, scrubNowMs)
	}
	var dropItem bool
	edited, err := jsonedit.Edit(workSlice, func(sub *jsonedit.Doc) {
		dropItem = rewriteInputElement(sub, workSlice, sub.Root(), idx, effTurnID, ids, allowCustomBase, responsesLite, emulateClient, profile, mappableCallIDs)
	})
	if dropItem {
		return nil
	}
	if err != nil {
		return workSlice
	}
	return ensureOuterTypeAndIDFirst(edited)
}

// ensureOuterTypeAndIDFirst enforces official codex-rs ResponseItem serde field order
// (#[serde(tag = "type")]) on "message" and "additional_tools" objects: "type" 1st, "id" 2nd ([P2] F-6).
func ensureOuterTypeAndIDFirst(raw []byte) []byte {
	obj := parseBytesReadOnly(raw)
	if !obj.IsObject() {
		return raw
	}
	typVal := obj.Get("type")
	if typVal.Type != gjson.String || (typVal.Str != "message" && typVal.Str != "additional_tools" && typVal.Str != "reasoning") {
		return raw
	}
	idVal := obj.Get("id")
	hasID := idVal.Exists()
	if isAlreadyTypeAndIDFirst(obj, hasID) {
		return raw
	}
	out := make([]byte, 0, len(raw)+4)
	out = append(out, `{"type":`...)
	out = append(out, sliceOfResult(raw, typVal)...)
	if hasID {
		out = append(out, `,"id":`...)
		out = append(out, sliceOfResult(raw, idVal)...)
	}
	obj.ForEach(func(k, v gjson.Result) bool {
		if k.Str == "type" || k.Str == "id" {
			return true
		}
		out = append(out, ',')
		out = append(out, sliceOfResult(raw, k)...)
		out = append(out, ':')
		out = append(out, sliceOfResult(raw, v)...)
		return true
	})
	out = append(out, '}')
	return out
}

func isAlreadyTypeAndIDFirst(obj gjson.Result, hasID bool) bool {
	pos, typeCount, idCount := 0, 0, 0
	ordered := true
	obj.ForEach(func(k, _ gjson.Result) bool {
		switch k.Str {
		case "type":
			typeCount++
			if pos != 0 || typeCount > 1 {
				ordered = false
			}
		case "id":
			idCount++
			if pos != 1 || idCount > 1 {
				ordered = false
			}
		}
		pos++
		return true
	})
	return ordered && typeCount == 1 && (!hasID || idCount == 1)
}

func collectNonEmptyItems(items ...[]byte) [][]byte {
	var out [][]byte
	for _, it := range items {
		if len(it) > 0 {
			out = append(out, it)
		}
	}
	return out
}

func joinJSONArray(items [][]byte) []byte {
	if len(items) == 0 {
		return []byte("[]")
	}
	total := 2 + len(items) - 1
	for _, it := range items {
		total += len(it)
	}
	out := make([]byte, 0, total)
	out = append(out, '[')
	for i, it := range items {
		if i > 0 {
			out = append(out, ',')
		}
		out = append(out, it...)
	}
	out = append(out, ']')
	return out
}
