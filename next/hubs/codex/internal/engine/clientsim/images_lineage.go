package clientsim

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/simstate"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
)

type inboundImageLineageHints struct {
	imageTurnID string
	tmThreadID  string
	tmSessionID string
	tmTurnID    string
	hdrThreadID string
	hdrSessID   string
	bodyPCK     string
}

func (h inboundImageLineageHints) empty() bool {
	return h.imageTurnID == "" && h.tmThreadID == "" && h.tmSessionID == "" &&
		h.tmTurnID == "" && h.hdrThreadID == "" && h.hdrSessID == "" && h.bodyPCK == ""
}

func extractInboundImageLineageHints(inboundHeaders map[string]string, rawBody []byte) inboundImageLineageHints {
	var h inboundImageLineageHints
	if len(inboundHeaders) > 0 {
		h.imageTurnID = strings.TrimSpace(codexprim.LookupHeaderCI(inboundHeaders, wiredisguise.ImageTurnIDHeader))
		h.hdrThreadID = strings.TrimSpace(codexprim.LookupHeaderCI(inboundHeaders, "thread-id"))
		h.hdrSessID = strings.TrimSpace(codexprim.LookupHeaderCI(inboundHeaders, "session-id"))
		if rawTM := strings.TrimSpace(codexprim.LookupHeaderCI(inboundHeaders, "x-codex-turn-metadata")); rawTM != "" && gjson.Valid(rawTM) {
			tm := gjson.Parse(rawTM)
			h.tmThreadID = strings.TrimSpace(tm.Get("thread_id").Str)
			h.tmSessionID = strings.TrimSpace(tm.Get("session_id").Str)
			h.tmTurnID = strings.TrimSpace(tm.Get("turn_id").Str)
		}
	}
	if len(rawBody) > 0 && gjson.ValidBytes(rawBody) {
		h.bodyPCK = strings.TrimSpace(gjson.GetBytes(rawBody, "prompt_cache_key").Str)
	}
	return h
}

func appendUniqueLower(dst []string, v string) []string {
	norm := strings.ToLower(strings.TrimSpace(v))
	if norm == "" || slices.Contains(dst, norm) {
		return dst
	}
	return append(dst, norm)
}

func buildImageCandidateThreads(salt string, userID, apiKeyID int64, h inboundImageLineageHints, nowMs int64) []string {
	var out []string
	addEntity := func(raw string, isPCK bool) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		pfx, bare := codexprim.SplitPrefixedSessionKey(trimmed)
		target := trimmed
		if pfx != "" && bare != "" && pfx != "cc_sess" && pfx != "cc_sub" {
			target = bare
		}
		out = appendUniqueLower(out, wiredisguise.ResolveEntityUUIDv7ForCaller(salt, userID, apiKeyID, target, 0, nowMs, false))
		out = appendUniqueLower(out, wiredisguise.ResolveEntityUUIDv7ForCaller(salt, userID, apiKeyID, target, 0, nowMs, true))
		if isPCK && pfx == "" {
			if _, isV7 := wiredisguise.CanonicalUUIDv7At(trimmed, nowMs); !isV7 {
				out = appendUniqueLower(out, wiredisguise.SaltedEntityUUIDv7ForCaller(salt, userID, apiKeyID, "pck:"+trimmed, 0, nowMs))
			}
		}
	}
	addEntity(h.tmThreadID, false)
	addEntity(h.hdrThreadID, false)
	addEntity(h.tmSessionID, false)
	addEntity(h.hdrSessID, false)
	addEntity(h.bodyPCK, true)
	return out
}

func buildImageCandidateTurns(salt string, userID, apiKeyID int64, h inboundImageLineageHints, nowMs int64) []string {
	var out []string
	for _, raw := range []string{h.imageTurnID, h.tmTurnID} {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		out = appendUniqueLower(out, trimmed)
		out = appendUniqueLower(out, wiredisguise.ResolveTurnUUIDv7ForCaller(salt, userID, apiKeyID, trimmed, 0, 0, nowMs, false))
		out = appendUniqueLower(out, wiredisguise.ResolveTurnUUIDv7ForCaller(salt, userID, apiKeyID, trimmed, 0, 0, nowMs, true))
	}
	return out
}

func reuseMainConversationImageLineage(
	ctx context.Context,
	stateMgr *simstate.Manager,
	accountID, userID, apiKeyID int64,
	inboundHeaders map[string]string,
	rawBody []byte,
	ids wiredisguise.TurnIdentity,
	nowMs int64,
) (wiredisguise.TurnIdentity, string) {
	if stateMgr == nil || accountID <= 0 {
		return ids, ""
	}
	hints := extractInboundImageLineageHints(inboundHeaders, rawBody)
	if hints.empty() {
		return ids, ""
	}
	candThreads := buildImageCandidateThreads(ids.Salt, userID, apiKeyID, hints, nowMs)
	candTurns := buildImageCandidateTurns(ids.Salt, userID, apiKeyID, hints, nowMs)
	callerScope := simstate.FormatCallerScope(userID, apiKeyID)
	match, ok := stateMgr.LookupImageLineage(ctx, accountID, callerScope, candThreads, candTurns, nowMs)
	if !ok {
		return ids, ""
	}
	bareSess, hdrSess := splitPooledSessionID(cmp.Or(match.SessionID, match.ThreadID))
	resolved := wiredisguise.ApplyResolvedLineage(ids, wiredisguise.LineageOverride{
		LogicalThreadID: match.ThreadID,
		ThreadID:        match.ThreadID,
		SessionID:       bareSess,
		HeaderSessionID: hdrSess,
		PromptCacheKey:  hdrSess,
		TurnID:          match.TurnID,
		RootTurnID:      match.RootTurnID,
	})
	return resolved, match.ChatModel
}
