package wiredisguise

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

type messageContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// messageItem matches codex-rs ResponseItem::Message (#[serde(tag = "type")]),
// serializing "type" BEFORE "id" ([P2] F-6).
type messageItem struct {
	Type        string           `json:"type"`
	ID          string           `json:"id,omitempty"`
	Role        string           `json:"role"`
	Content     []messageContent `json:"content"`
	Passthrough json.RawMessage  `json:"internal_chat_message_metadata_passthrough,omitempty"`
}

func roleMessageItemWithPassthrough(role, text, itemID string, passthrough []byte) []byte {
	return marshalJSONNoEscape(messageItem{
		Type:        "message",
		ID:          itemID,
		Role:        role,
		Content:     []messageContent{{Type: "input_text", Text: text}},
		Passthrough: passthrough,
	})
}

// UserMessageJSON constructs a single-element Responses input JSON array containing
// a user input_text message (used by BuildTestRequest).
func UserMessageJSON(text string) []byte {
	item := roleMessageItemWithPassthrough("user", text, "", nil)
	out := make([]byte, 0, len(item)+2)
	out = append(out, '[')
	out = append(out, item...)
	out = append(out, ']')
	return out
}

func threadBaseTimestampID(ids TurnIdentity) string {
	return cmp.Or(ids.ThreadID, ids.LogicalThreadID)
}

func threadItemTimestampMs(ids TurnIdentity, idx int) int64 {
	if ids.plannedItemTsMs >= minPlausibleUUIDv7Ms {
		return ids.plannedItemTsMs
	}
	turnTs := ids.TurnTimestampMs
	if turnTs < minPlausibleUUIDv7Ms && ids.NowMs >= minPlausibleUUIDv7Ms {
		turnTs = ids.NowMs
	}
	ts := turnTs
	if thrTs, ok := codexprim.ExtractUUIDv7UnixMs(threadBaseTimestampID(ids)); ok && thrTs >= minPlausibleUUIDv7Ms {
		floor := thrTs + 2
		if turnTs >= minPlausibleUUIDv7Ms && thrTs > turnTs {
			floor = max(minPlausibleUUIDv7Ms, turnTs-500)
		}
		ts = floor + int64(idx)
	} else if turnTs >= minPlausibleUUIDv7Ms {
		ts = max(minPlausibleUUIDv7Ms, turnTs-500) + int64(idx)
	}
	if turnTs >= minPlausibleUUIDv7Ms && ts > turnTs {
		ts = turnTs
	}
	if ids.NowMs >= minPlausibleUUIDv7Ms && ts > ids.NowMs {
		ts = ids.NowMs
	}
	return ts
}

func logicalThreadID(ids TurnIdentity) string {
	return cmp.Or(ids.LogicalThreadID, ids.ThreadID)
}

// statelessHistoricalUserTurnID derives the ID of user turn uIdx; clock is newStatelessTurnClock(ids), shared by the
// turns of one request in ascending order.
func statelessHistoricalUserTurnID(ids TurnIdentity, clock *historicalTurnClock, uIdx int, src []byte, userItem gjson.Result) string {
	logicalThr := logicalThreadID(ids)
	seed := "uturn:" + strconv.Itoa(uIdx) + ":" + userTurnItemDigest(src, userItem)
	turnExplicitTs := ids.StatelessTurnTs
	if clock != nil {
		turnExplicitTs = clock.at(uIdx)
	}
	cand := SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, "turn:"+logicalThr+":"+seed, turnExplicitTs, ids.NowMs)
	if len(ids.TurnIDMap) > 0 {
		if mapped, ok := ids.TurnIDMap[strings.ToLower(cand)]; ok && strings.TrimSpace(mapped) != "" {
			return strings.TrimSpace(mapped)
		}
	}
	return clampItemUUIDv7ToThread(cand, ids)
}

func isConfigUpdateItem(item gjson.Result) bool {
	return item.IsObject() && strings.TrimSpace(item.Get("type").Str) == "configuration_update"
}

func isAdditionalToolsItem(item gjson.Result) bool {
	return item.IsObject() && strings.TrimSpace(item.Get("type").Str) == "additional_tools"
}

func filterConfigurationUpdates(arr []gjson.Result, supportsUpdates bool) (kept []gjson.Result, modified bool) {
	hasCU := false
	for _, item := range arr {
		if isConfigUpdateItem(item) {
			hasCU = true
			break
		}
	}
	if !hasCU {
		return arr, false
	}
	kept = make([]gjson.Result, 0, len(arr))
	for i, item := range arr {
		if isConfigUpdateItem(item) && (!supportsUpdates || (i+1 < len(arr) && isConfigUpdateItem(arr[i+1]))) {
			modified = true
			continue
		}
		kept = append(kept, item)
	}
	return kept, modified
}

func planInputTurnIDsFromItems(src []byte, items []gjson.Result, ids TurnIdentity, prewarm bool) (firstTurnID string, perElemTurnID []string) {
	if prewarm {
		return "", nil
	}
	if len(items) == 0 {
		return ids.TurnID, nil
	}
	type userTurnMark struct {
		idx  int
		item gjson.Result
	}
	var marks []userTurnMark
	for i, item := range items {
		if isActiveUserTurnItem(src, item) {
			marks = append(marks, userTurnMark{idx: i, item: item})
		}
	}
	if len(marks) <= 1 {
		return ids.TurnID, nil
	}
	turnIDs := make([]string, len(marks))
	clock := newStatelessTurnClock(ids)
	for k := 0; k < len(marks)-1; k++ {
		if k < len(ids.TurnHistory) && strings.TrimSpace(ids.TurnHistory[k]) != "" {
			turnIDs[k] = strings.TrimSpace(ids.TurnHistory[k])
		} else {
			turnIDs[k] = statelessHistoricalUserTurnID(ids, clock, k, src, marks[k].item)
		}
	}
	turnIDs[len(marks)-1] = ids.TurnID

	perElemTurnID = make([]string, len(items))
	curTurn := turnIDs[0]
	nextMark := 1
	for i := range items {
		if nextMark < len(marks) && i == marks[nextMark].idx {
			curTurn = turnIDs[nextMark]
			nextMark++
		}
		perElemTurnID[i] = curTurn
	}
	return turnIDs[0], perElemTurnID
}

func rewriteAndBuildFinalInput(
	src []byte,
	input gjson.Result,
	atItem []byte,
	devPrefix []byte,
	ids TurnIdentity,
	prewarm, responsesLite, emulateClient bool,
	profile ModelProfile,
) []byte {
	leadDevs := collectNonEmptyItems(atItem, devPrefix)
	switch {
	case !input.Exists() || input.Type == gjson.Null:
		return joinJSONArray(leadDevs)
	case input.Type == gjson.String:
		return rewriteStringInput(src, input, leadDevs, ids, prewarm, responsesLite)
	case input.IsObject():
		return rewriteSingleObjectInput(src, input, atItem, devPrefix, leadDevs, ids, prewarm, responsesLite, emulateClient, profile)
	case input.IsArray():
		return rewriteArrayInput(src, input, atItem, devPrefix, ids, prewarm, responsesLite, emulateClient, profile)
	default:
		return sliceOfResult(src, input)
	}
}

func rewriteStringInput(src []byte, input gjson.Result, leadDevs [][]byte, ids TurnIdentity, prewarm, responsesLite bool) []byte {
	firstTurnID := ids.TurnID
	if prewarm {
		firstTurnID = ""
	}
	rawStrLiteral := sliceOfResult(src, input)
	if len(rawStrLiteral) <= 1024 && strings.TrimSpace(input.Str) == "" {
		return joinJSONArray(leadDevs)
	}
	cleanedText := scrubUserText(input.Str, ids.NowMs)
	if cleanedText != input.Str {
		rawStrLiteral = marshalJSONNoEscape(cleanedText)
	}
	itemTsMs := threadItemTimestampMs(ids, 0)
	userID := "msg_" + SaltedEntityUUIDv7ForCaller(ids.Salt, ids.UserID, ids.ApiKeyID, "msg_user:0:"+bodyDigestSeed(rawStrLiteral), itemTsMs, ids.NowMs)
	userItem := rawTextMessageItemWithID("user", rawStrLiteral, cleanedText, userID, firstTurnID, itemTsMs, responsesLite)
	return joinJSONArray(collectNonEmptyItems(append(slices.Clone(leadDevs), userItem)...))
}

func rewriteSingleObjectInput(
	src []byte,
	input gjson.Result,
	atItem, devPrefix []byte,
	leadDevs [][]byte,
	ids TurnIdentity,
	prewarm, responsesLite, emulateClient bool,
	profile ModelProfile,
) []byte {
	if isConfigUpdateItem(input) && !profile.SupportsReasoningEffortUpdates {
		return joinJSONArray(leadDevs)
	}
	firstTurnID := ids.TurnID
	if prewarm {
		firstTurnID = ""
	}
	if plannedTs, allowHist := planInputItemTimestamps(src, []gjson.Result{input}, ids); allowHist {
		ids.allowHistoricalItemTs = true
		if len(plannedTs) > 0 {
			ids.plannedItemTsMs = plannedTs[0]
		}
	}
	mappableCallIDs := collectMappableCallIDs(input, ids.ForceSalted)
	editedObj := rewriteOneInputObject(sliceOfResult(src, input), 0, firstTurnID, ids, responsesLite, emulateClient, profile, mappableCallIDs)
	if len(atItem) == 0 && len(devPrefix) > 0 && isAdditionalToolsItem(input) {
		return joinJSONArray(collectNonEmptyItems(editedObj, devPrefix))
	}
	return joinJSONArray(collectNonEmptyItems(append(slices.Clone(leadDevs), editedObj)...))
}

func rewriteArrayInput(
	src []byte,
	input gjson.Result,
	atItem, devPrefix []byte,
	ids TurnIdentity,
	prewarm, responsesLite, emulateClient bool,
	profile ModelProfile,
) []byte {
	kept, _ := filterConfigurationUpdates(input.Array(), profile.SupportsReasoningEffortUpdates)
	firstTurnID, perElemTurnID := planInputTurnIDsFromItems(src, kept, ids, prewarm)
	plannedTs, allowHist := planInputItemTimestamps(src, kept, ids)
	if allowHist {
		ids.allowHistoricalItemTs = true
	}
	mappableCallIDs := collectMappableCallIDs(input, ids.ForceSalted)
	insertDevAfterFirstAT := len(atItem) == 0 && len(devPrefix) > 0 && len(kept) > 0 && isAdditionalToolsItem(kept[0])

	outItems := make([][]byte, 0, len(kept)+2)
	if len(atItem) > 0 {
		outItems = append(outItems, atItem)
	}
	if len(devPrefix) > 0 && !insertDevAfterFirstAT {
		outItems = append(outItems, devPrefix)
	}
	for idx, elem := range kept {
		elemTurn := firstTurnID
		if idx < len(perElemTurnID) {
			elemTurn = perElemTurnID[idx]
		}
		elemIDs := ids
		if idx < len(plannedTs) {
			elemIDs.plannedItemTsMs = plannedTs[idx]
		}
		editedElem := rewriteOneInputObject(sliceOfResult(src, elem), idx, elemTurn, elemIDs, responsesLite, emulateClient, profile, mappableCallIDs)
		if len(editedElem) > 0 {
			outItems = append(outItems, editedElem)
		}
		if idx == 0 && insertDevAfterFirstAT {
			outItems = append(outItems, devPrefix)
		}
	}
	return joinJSONArray(outItems)
}
