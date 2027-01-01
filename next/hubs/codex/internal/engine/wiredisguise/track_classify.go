package wiredisguise

import (
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func isOfficialCodexOriginator(orig string) bool {
	lower := strings.ToLower(strings.TrimSpace(orig))
	if lower == "" {
		return false
	}
	return strings.HasPrefix(lower, "codex_") ||
		strings.HasPrefix(lower, "codex-") ||
		strings.HasPrefix(lower, "codex ")
}

// hasOfficialCodexHeaderMarkers looks at the headers and the client_metadata keys only an official client sets.
// x-codex-turn-state is not one of them: the Hub returns it to every caller and puts the handshake's value into turns.
func hasOfficialCodexHeaderMarkers(cm gjson.Result, inboundHeaders map[string]string) bool {
	if isOfficialCodexOriginator(firstNonEmpty(cm.Get("originator").Str, codexprim.LookupHeaderCI(inboundHeaders, "originator"))) {
		return true
	}
	for _, key := range []string{
		"x-codex-window-id",
		"x-codex-installation-id",
		"x-codex-guardian",
		"x-openai-subagent",
		"x-openai-memgen-request",
	} {
		if strings.TrimSpace(cm.Get(key).Str) != "" || codexprim.LookupHeaderCI(inboundHeaders, key) != "" {
			return true
		}
	}
	return false
}

// isOfficialCodexSender reports whether the request comes from an official client, or from the Hub itself (probes). It
// decides the layout, the <environment_context> normalization and the reasoning summary default: everything else is third
// party. It goes by the headers and client_metadata, which guardian and memory requests always have. Top-level base
// instructions are the one exception in the body: older clients identify themselves only by the originator header, which
// the core does not forward. Input never counts, as anyone may quote an official prompt there.
func isOfficialCodexSender(root, cm gjson.Result, inboundHeaders map[string]string, env InboundEnvelope) bool {
	return env.IsProbe || env.HasCodexTurnMetadata ||
		hasOfficialCodexHeaderMarkers(cm, inboundHeaders) ||
		isOfficialCodexBaseInstructions(root.Get("instructions").Str)
}

func findLeadingInputOfficialBase(inField gjson.Result, supportsEffortUpdates bool) int {
	if inField.IsArray() {
		kept, _ := filterConfigurationUpdates(inField.Array(), supportsEffortUpdates)
		for i := 0; i < len(kept) && i <= 1; i++ {
			if i == 0 && isAdditionalToolsItem(kept[0]) {
				continue
			}
			if _, ok := extractSingleOfficialBaseText(kept[i]); ok {
				return i
			}
			break
		}
		return -1
	}
	if inField.IsObject() {
		if _, ok := extractSingleOfficialBaseText(inField); ok {
			return 0
		}
	}
	return -1
}

func extractSingleOfficialBaseText(elem gjson.Result) (string, bool) {
	if !elem.IsObject() {
		return "", false
	}
	role := elem.Get("role").Str
	if role != "developer" && role != "system" {
		return "", false
	}
	typ := strings.TrimSpace(elem.Get("type").Str)
	if typ != "" && typ != "message" {
		return "", false
	}
	content := elem.Get("content")
	if content.Type == gjson.String {
		return content.Str, isOfficialCodexBaseInstructions(content.Str)
	}
	if !content.IsArray() {
		return "", false
	}
	parts := content.Array()
	if len(parts) != 1 || parts[0].Get("text").Type != gjson.String {
		return "", false
	}
	txt := parts[0].Get("text").Str
	return txt, isOfficialCodexBaseInstructions(txt)
}
