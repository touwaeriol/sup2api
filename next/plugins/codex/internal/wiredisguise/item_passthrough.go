package wiredisguise

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// itemForbidsPassthrough reports ResponseItem variants lacking
// internal_chat_message_metadata_passthrough. Note ([P2] F-4): "context_compaction"
// in codex-rs/protocol/src/models.rs:1420-1431 explicitly carries passthrough and is NOT forbidden.
func itemForbidsPassthrough(typ string) bool {
	switch typ {
	case "additional_tools", "configuration_update", "compaction_trigger":
		return true
	default:
		return false
	}
}

func messageContentIsEmptyArray(item gjson.Result) bool {
	typ := strings.TrimSpace(item.Get("type").Str)
	if typ != "" && typ != "message" && typ != "agent_message" {
		return false
	}
	c := item.Get("content")
	return c.IsArray() && len(c.Array()) == 0
}

func rewriteInputPassthrough(
	d *jsonedit.Doc,
	item gjson.Result,
	idx int,
	finalItemID, effTurnID string,
	ids TurnIdentity,
	responsesLite bool,
	mappableCallIDs map[string]bool,
) {
	if !item.IsObject() {
		return
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	pt := item.Get("internal_chat_message_metadata_passthrough")
	if itemForbidsPassthrough(typ) {
		if pt.Exists() {
			d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		}
		return
	}
	if pt.Exists() && pt.IsObject() {
		sanitizeExistingPassthrough(d, item, pt, idx, finalItemID, ids, responsesLite, mappableCallIDs)
		return
	}
	if !isClientAllocatedInputItem(item) {
		if pt.Exists() {
			d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		}
		return
	}

	itemTsMs := itemTimestampMs(finalItemID, ids, idx)
	if toolOutputItemPrefix(typ) != "" {
		d.Object(item).Set("internal_chat_message_metadata_passthrough", buildToolOutputPassthroughJSON(effTurnID, itemTsMs))
		return
	}
	if typ != "" && typ != "message" {
		return
	}
	switch item.Get("role").Str {
	case "user":
		d.Object(item).Set("internal_chat_message_metadata_passthrough", buildUserMessagePassthroughJSON(item.Get("content"), effTurnID, itemTsMs, responsesLite))
	case "developer", "system":
		d.Object(item).Set("internal_chat_message_metadata_passthrough", buildDeveloperMessagePassthroughJSON(item.Get("content"), effTurnID, itemTsMs, responsesLite))
	}
}

func sanitizeExistingPassthrough(
	d *jsonedit.Doc,
	item, pt gjson.Result,
	idx int,
	finalItemID string,
	ids TurnIdentity,
	responsesLite bool,
	mappableCallIDs map[string]bool,
) {
	var dropKeys []string
	keptCount := 0
	fixCreateTime := false
	emptyMsgContent := messageContentIsEmptyArray(item)

	pt.ForEach(func(k, v gjson.Result) bool {
		switch k.Str {
		case "turn_id", "cell_id":
			if v.Type == gjson.String && strings.TrimSpace(v.Str) != "" {
				keptCount++
			} else {
				dropKeys = append(dropKeys, k.Str)
			}
		case "create_time":
			keptCount++
			f := v.Float()
			if v.Type != gjson.Number || !(f > 0) || math.IsNaN(f) || math.IsInf(f, 0) ||
				(ids.NowMs >= minPlausibleUUIDv7Ms && f*1000 > float64(ids.NowMs)) {
				fixCreateTime = true
			}
		case "content_item_kinds", "executed_tool_calls":
			if v.IsArray() {
				keptCount++
			} else {
				dropKeys = append(dropKeys, k.Str)
			}
		case "content_item_metadata":
			if responsesLite && v.IsArray() && len(v.Array()) > 0 && !emptyMsgContent {
				keptCount++
			} else {
				dropKeys = append(dropKeys, k.Str)
			}
		case "tool_calls_complete":
			if v.Type == gjson.True || v.Type == gjson.False {
				keptCount++
			} else {
				dropKeys = append(dropKeys, k.Str)
			}
		default:
			dropKeys = append(dropKeys, k.Str)
		}
		return true
	})

	var reclassifyKinds []string
	var reclassifyMetas []json.RawMessage
	reclassifyMsg := false
	if ids.ForceSalted {
		reclassifyKinds, reclassifyMetas, reclassifyMsg = classifyForceSaltedMessageParts(item, responsesLite)
	}
	if keptCount == 0 && !reclassifyMsg {
		d.Object(item).Delete("internal_chat_message_metadata_passthrough")
		return
	}
	ptObj := d.Object(pt)
	for _, dk := range dropKeys {
		ptObj.Delete(dk)
	}
	if reclassifyMsg {
		ptObj.Set("content_item_kinds", marshalJSONNoEscape(reclassifyKinds))
		if responsesLite && len(reclassifyMetas) > 0 && !emptyMsgContent {
			ptObj.Set("content_item_metadata", marshalJSONNoEscape(reclassifyMetas))
		} else {
			ptObj.Delete("content_item_metadata")
		}
	}
	if fixCreateTime {
		itemTsMs := itemTimestampMs(finalItemID, ids, idx)
		if itemTsMs <= 0 {
			if ids.NowMs >= minPlausibleUUIDv7Ms {
				itemTsMs = ids.NowMs
			} else {
				itemTsMs = fallbackEpoch2026Ms
			}
		}
		if ids.NowMs >= minPlausibleUUIDv7Ms && itemTsMs > ids.NowMs {
			itemTsMs = ids.NowMs
		}
		ptObj.Set("create_time", []byte(formatUnixMillisAsFloatSec(itemTsMs)))
	}
	rewritePassthroughIDs(d, pt, ptObj, ids, mappableCallIDs)
}

func rewritePassthroughExecutedToolCall(d *jsonedit.Doc, tc gjson.Result, ids TurnIdentity) {
	if !tc.IsObject() {
		return
	}
	tc.ForEach(func(k, v gjson.Result) bool {
		if (k.Str != "call_id" && k.Str != "id") || v.Type != gjson.String {
			return true
		}
		raw := strings.TrimSpace(v.Str)
		if raw == "" {
			return true
		}
		if mapped := saltedHistoricalCallID(raw, ids); v.Str != mapped {
			d.Replace(v, []byte(strconv.Quote(mapped)))
		}
		return true
	})
}

func rewritePassthroughIDs(
	d *jsonedit.Doc,
	pt gjson.Result,
	ptObj jsonedit.Object,
	ids TurnIdentity,
	mappableCallIDs map[string]bool,
) {
	if ptTurn := pt.Get("turn_id"); ptTurn.Type == gjson.String {
		if rawTurn := strings.TrimSpace(ptTurn.Str); rawTurn != "" {
			if mappedTurn := mapPassthroughTurnID(rawTurn, ids); mappedTurn != ptTurn.Str {
				ptObj.Set("turn_id", []byte(strconv.Quote(mappedTurn)))
			}
		}
	}
	if ptCell := pt.Get("cell_id"); ptCell.Type == gjson.String {
		if rawCell := strings.TrimSpace(ptCell.Str); rawCell != "" && (ids.ForceSalted || mappableCallIDs[rawCell]) {
			if mappedCell := saltedHistoricalCallID(rawCell, ids); mappedCell != ptCell.Str {
				ptObj.Set("cell_id", []byte(strconv.Quote(mappedCell)))
			}
		}
	}
	if !ids.ForceSalted {
		return
	}
	if etc := pt.Get("executed_tool_calls"); etc.IsArray() {
		jsonedit.EachElement(etc, func(tc gjson.Result) {
			rewritePassthroughExecutedToolCall(d, tc, ids)
		})
	}
}

func mapPassthroughTurnID(rawTurn string, ids TurnIdentity) string {
	if len(ids.TurnIDMap) > 0 {
		if mapped, ok := ids.TurnIDMap[rawTurn]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
		if mapped, ok := ids.TurnIDMap[strings.ToLower(strings.TrimSpace(rawTurn))]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
	}
	resolved := ResolveEntityUUIDv7(ids.Salt, ids.ApiKeyID, rawTurn, 0, ids.NowMs, ids.ForceSalted)
	return clampItemUUIDv7ToThread(resolved, ids)
}

func itemTimestampMs(finalItemID string, ids TurnIdentity, idx int) int64 {
	if _, uuidPart, ok := splitClientItemID(finalItemID); ok {
		if ms, valid := codexprim.ExtractUUIDv7UnixMs(uuidPart); valid && isPlausibleTimestampMs(ms, ids.NowMs) {
			if ids.NowMs >= minPlausibleUUIDv7Ms && ms > ids.NowMs {
				return ids.NowMs
			}
			return ms
		}
	}
	return threadItemTimestampMs(ids, idx)
}

func formatUnixMillisAsFloatSec(tsMs int64) string {
	if tsMs <= 0 {
		return "0.0"
	}
	sec := tsMs / 1000
	rem := tsMs % 1000
	if rem == 0 {
		return strconv.FormatInt(sec, 10) + ".0"
	}
	frac := strings.TrimRight(fmt.Sprintf("%03d", rem), "0")
	return strconv.FormatInt(sec, 10) + "." + frac
}

func buildToolOutputPassthroughJSON(effTurnID string, itemTsMs int64) []byte {
	var buf bytes.Buffer
	buf.Grow(96)
	buf.WriteByte('{')
	if effTurnID != "" {
		buf.WriteString(`"turn_id":`)
		buf.WriteString(strconv.Quote(effTurnID))
		buf.WriteByte(',')
	}
	buf.WriteString(`"create_time":`)
	buf.WriteString(formatUnixMillisAsFloatSec(itemTsMs))
	buf.WriteByte('}')
	return buf.Bytes()
}

func buildUserMessagePassthroughJSON(content gjson.Result, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	kinds, metas := classifyUserContentParts(content, responsesLite)
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, kinds, metas, responsesLite)
}

func buildPromotedInstructionsPassthroughJSON(text string, responsesLite bool) []byte {
	kind := "generic.developer_instructions"
	meta := provenanceDevJSON
	if isOfficialCodexBaseInstructions(text) {
		kind = "model.base_instructions"
		meta = provenanceHarnessJSON
	}
	var metas []json.RawMessage
	if responsesLite {
		metas = []json.RawMessage{meta}
	}
	return marshalMessagePassthroughJSON("", 0, false, []string{kind}, metas, responsesLite)
}

func buildDeveloperMessagePassthroughJSON(content gjson.Result, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	kinds, metas := classifyDeveloperContentParts(content, responsesLite)
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, kinds, metas, responsesLite)
}

func buildDeveloperTextPassthroughJSON(text, effTurnID string, itemTsMs int64, responsesLite bool) []byte {
	k, m := classifyDeveloperTextKindAndMeta(text)
	var metas []json.RawMessage
	if responsesLite {
		metas = []json.RawMessage{m}
	}
	return marshalMessagePassthroughJSON(effTurnID, itemTsMs, true, []string{k}, metas, responsesLite)
}

func marshalMessagePassthroughJSON(
	effTurnID string,
	itemTsMs int64,
	includeTurnAndTime bool,
	kinds []string,
	metas []json.RawMessage,
	responsesLite bool,
) []byte {
	var buf bytes.Buffer
	buf.Grow(160)
	buf.WriteByte('{')
	needComma := false
	if includeTurnAndTime {
		if effTurnID != "" {
			buf.WriteString(`"turn_id":`)
			buf.WriteString(strconv.Quote(effTurnID))
			needComma = true
		}
		if needComma {
			buf.WriteByte(',')
		}
		buf.WriteString(`"create_time":`)
		buf.WriteString(formatUnixMillisAsFloatSec(itemTsMs))
		needComma = true
	}
	if needComma {
		buf.WriteByte(',')
	}
	buf.WriteString(`"content_item_kinds":`)
	buf.Write(marshalJSONNoEscape(kinds))
	if responsesLite && len(metas) > 0 {
		buf.WriteString(`,"content_item_metadata":`)
		buf.Write(marshalJSONNoEscape(metas))
	}
	buf.WriteByte('}')
	return buf.Bytes()
}
