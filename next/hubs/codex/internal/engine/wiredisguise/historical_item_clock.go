package wiredisguise

import (
	"math"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func (ids TurnIdentity) allowHistoricalTimestamps() bool {
	return ids.allowHistoricalItemTs ||
		isResumedOrForkedHistoryInit(ids.LockedHistoryInit) ||
		len(ids.TurnHistory) > 0
}

func effectiveItemCeilingMs(ids TurnIdentity) int64 {
	var ceiling int64
	if ids.TurnTimestampMs >= minPlausibleUUIDv7Ms {
		ceiling = ids.TurnTimestampMs
	}
	if ids.NowMs >= minPlausibleUUIDv7Ms && (ceiling == 0 || ceiling > ids.NowMs) {
		ceiling = ids.NowMs
	}
	return ceiling
}

func extractPlausiblePassthroughCreateMs(item gjson.Result, nowMs int64) int64 {
	pt := item.Get("internal_chat_message_metadata_passthrough")
	if !pt.IsObject() {
		return 0
	}
	ct := pt.Get("create_time")
	f := ct.Float()
	if ct.Type != gjson.Number || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	ms := int64(math.Round(f * 1000))
	if !isPlausibleTimestampMs(ms, nowMs) {
		return 0
	}
	if nowMs >= minPlausibleUUIDv7Ms && ms > nowMs {
		return nowMs
	}
	return ms
}

func extractPlausibleClientItemV7Ms(item gjson.Result, nowMs int64) int64 {
	idRes := item.Get("id")
	if idRes.Type != gjson.String {
		return 0
	}
	rawID := strings.TrimSpace(idRes.Str)
	if _, uuidPart, ver, ok := matchOfficialClientItemID(item, rawID); ok && ver == 7 {
		_, tsMs := extractPlausibleV7OriginTs(uuidPart, nowMs)
		return tsMs
	}
	return 0
}

func absDiffMs(a, b int64) int64 {
	if a >= b {
		return a - b
	}
	return b - a
}

type rawItemTimeCue struct {
	ptMs       int64
	v7Ms       int64
	isUserTurn bool
	isReplay   bool
}

func scanItemTimeCues(src []byte, items []gjson.Result, nowMs int64) ([]rawItemTimeCue, int, bool) {
	cues := make([]rawItemTimeCue, len(items))
	userTurns := 0
	hasReplay := false
	for i, it := range items {
		if !it.IsObject() {
			continue
		}
		typ := strings.TrimSpace(it.Get("type").Str)
		role := strings.TrimSpace(it.Get("role").Str)
		isUser := isActiveUserTurnItem(src, it)
		if isUser {
			userTurns++
		}
		isDevOrMeta := typ == "additional_tools" || typ == "configuration_update" ||
			((typ == "" || typ == "message") && (role == "developer" || role == "system" || role == "user"))
		if !isDevOrMeta {
			hasReplay = true
		}
		cues[i] = rawItemTimeCue{
			ptMs:       extractPlausiblePassthroughCreateMs(it, nowMs),
			v7Ms:       extractPlausibleClientItemV7Ms(it, nowMs),
			isUserTurn: isUser,
			isReplay:   !isDevOrMeta,
		}
	}
	return cues, userTurns, hasReplay
}

// planInputItemTimestamps plans monotonic millisecond timestamps across input[] items
// when the session is in resume/supplied_history mode or carries multi-turn history,
// keeping item UUIDv7s aligned with passthrough.create_time and never exceeding turnTS.
func planInputItemTimestamps(src []byte, items []gjson.Result, ids TurnIdentity) ([]int64, bool) {
	n := len(items)
	if n == 0 {
		return nil, ids.allowHistoricalTimestamps()
	}
	cues, userTurns, hasReplay := scanItemTimeCues(src, items, ids.NowMs)
	thrTs, _ := codexprim.ExtractUUIDv7UnixMs(threadBaseTimestampID(ids))
	hasPreThreadCue := false
	if thrTs >= minPlausibleUUIDv7Ms {
		for _, c := range cues {
			if (c.ptMs >= minPlausibleUUIDv7Ms && c.ptMs < thrTs) || (c.v7Ms >= minPlausibleUUIDv7Ms && c.v7Ms < thrTs && (userTurns > 1 || hasReplay)) {
				hasPreThreadCue = true
				break
			}
		}
	}
	allowHist := ids.allowHistoricalTimestamps() || userTurns > 1 || hasReplay || hasPreThreadCue
	if !allowHist {
		return nil, false
	}
	ceilingMs := effectiveItemCeilingMs(ids)
	raw := deriveRawHistoricalMillis(cues, userTurns, ids, thrTs, ceilingMs)
	return enforceMonotonicItemMillis(raw, ceilingMs), true
}

func deriveRawHistoricalMillis(cues []rawItemTimeCue, userTurns int, ids TurnIdentity, thrTs, ceilingMs int64) []int64 {
	n := len(cues)
	raw := make([]int64, n)
	firstAnchor, lastAnchor := -1, -1
	for i, c := range cues {
		switch {
		case c.ptMs >= minPlausibleUUIDv7Ms && c.v7Ms >= minPlausibleUUIDv7Ms && absDiffMs(c.ptMs, c.v7Ms) <= 1500:
			raw[i] = c.v7Ms
		case c.ptMs >= minPlausibleUUIDv7Ms:
			raw[i] = c.ptMs
		case c.v7Ms >= minPlausibleUUIDv7Ms:
			raw[i] = c.v7Ms
		}
		if raw[i] >= minPlausibleUUIDv7Ms {
			if firstAnchor < 0 {
				firstAnchor = i
			}
			lastAnchor = i
		}
	}
	if firstAnchor < 0 {
		return synthesizeUnanchoredTurnMillis(cues, userTurns, ids, thrTs, ceilingMs)
	}
	fillAnchoredGaps(raw, cues, firstAnchor, lastAnchor, ceilingMs)
	return raw
}

func fillAnchoredGaps(raw []int64, cues []rawItemTimeCue, firstAnchor, lastAnchor int, ceilingMs int64) {
	n := len(raw)
	for i := 0; i < firstAnchor; i++ {
		raw[i] = max(minPlausibleUUIDv7Ms, raw[firstAnchor]-int64(firstAnchor-i))
	}
	left := firstAnchor
	for left < lastAnchor {
		right := left + 1
		for right <= lastAnchor && raw[right] == 0 {
			right++
		}
		fillSpanBetweenAnchors(raw, left, right)
		left = right
	}
	inNewTailTurn := false
	for i := lastAnchor + 1; i < n; i++ {
		if cues[i].isUserTurn {
			inNewTailTurn = true
		}
		if inNewTailTurn && ceilingMs >= minPlausibleUUIDv7Ms {
			raw[i] = max(raw[i-1]+1, ceilingMs-int64(n-1-i))
		} else {
			raw[i] = raw[i-1] + 1
		}
	}
}

func fillSpanBetweenAnchors(raw []int64, left, right int) {
	gapCount := int64(right - left)
	if gapCount <= 1 {
		return
	}
	lTs, rTs := raw[left], raw[right]
	for i := left + 1; i < right; i++ {
		step := int64(i - left)
		if rTs > lTs {
			raw[i] = lTs + ((rTs-lTs)*step)/gapCount
		} else {
			raw[i] = lTs + step
		}
	}
}

func synthesizeUnanchoredTurnMillis(cues []rawItemTimeCue, userTurns int, ids TurnIdentity, thrTs, ceilingMs int64) []int64 {
	n := len(cues)
	out := make([]int64, n)
	refEnd := ceilingMs
	if refEnd < minPlausibleUUIDv7Ms {
		refEnd = max(thrTs, fallbackEpoch2026Ms) + int64(n)
	}
	turns := max(userTurns, 1)
	logicalThr := logicalThreadID(ids)
	turnBases := make([]int64, turns)
	turnBases[turns-1] = max(minPlausibleUUIDv7Ms, refEnd-int64(n))
	for u := turns - 2; u >= 0; u-- {
		gap := deterministicHistoricalGapMs(ids.Salt, logicalThr+":hist_item_turn:"+strconv.Itoa(u))
		turnBases[u] = max(minPlausibleUUIDv7Ms, turnBases[u+1]-gap)
	}
	curTurn := 0
	seenFirstUser := false
	offset := int64(0)
	for i, c := range cues {
		if c.isUserTurn {
			if seenFirstUser && curTurn+1 < turns {
				curTurn++
				offset = 0
			}
			seenFirstUser = true
		}
		out[i] = turnBases[curTurn] + offset
		offset++
	}
	return out
}

func enforceMonotonicItemMillis(raw []int64, ceilingMs int64) []int64 {
	n := len(raw)
	planned := make([]int64, n)
	for i := range n {
		ts := max(raw[i], minPlausibleUUIDv7Ms)
		if i > 0 && ts <= planned[i-1] {
			ts = planned[i-1] + 1
		}
		if ceilingMs >= minPlausibleUUIDv7Ms {
			maxAtI := max(minPlausibleUUIDv7Ms, ceilingMs-int64(n-1-i))
			if ts > maxAtI {
				ts = maxAtI
			}
			if i > 0 && ts < planned[i-1] {
				ts = min(ceilingMs, planned[i-1])
			}
		}
		planned[i] = ts
	}
	return planned
}
