package wiredisguise

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

const (
	claudeBrandSentence        = "You are Claude Code, Anthropic's official CLI for Claude."
	neutralCodingAgentSentence = "You are an interactive CLI coding agent."
	anthropicBillingPrefix     = "x-anthropic-billing-header:"
	contextNoteOpen            = "<context_note>"
	contextNoteClose           = "</context_note>"
)

// isOfficialCodexBaseInstructions reports whether text begins with an official
// built-in Codex base prompt template rather than custom or third-party instructions.
func isOfficialCodexBaseInstructions(text string) bool {
	trimmed := trimLeadingASCIIWhitespace(text)
	if strings.HasPrefix(trimmed, "You are a coding agent running in the Codex") {
		return true
	}
	rest, ok := strings.CutPrefix(trimmed, "You are Codex")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	c := rest[0]
	isWord := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
	return !isWord
}

func containsASCIIFold(s, needleLower string) bool {
	n := len(needleLower)
	if n == 0 || len(s) < n {
		return false
	}
	for i := 0; i <= len(s)-n; i++ {
		if strings.EqualFold(s[i:i+n], needleLower) {
			return true
		}
	}
	return false
}

func stripAnthropicBillingHeader(text string) string {
	if !containsASCIIFold(text, anthropicBillingPrefix) {
		return text
	}
	lines := strings.Split(text, "\n")
	kept := make([]string, 0, len(lines))
	removedPrev := false
	for _, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if strings.HasPrefix(strings.ToLower(trimmed), anthropicBillingPrefix) {
			removedPrev = true
			continue
		}
		if removedPrev && trimmed == "" {
			if len(kept) == 0 || strings.TrimSpace(strings.TrimSuffix(kept[len(kept)-1], "\r")) == "" {
				continue
			}
		}
		removedPrev = false
		kept = append(kept, line)
	}
	for len(kept) > 0 && strings.TrimSpace(strings.TrimSuffix(kept[len(kept)-1], "\r")) == "" && removedPrev {
		kept = kept[:len(kept)-1]
	}
	return strings.Join(kept, "\n")
}

func unwrapPairedTag(s, openTag, closeTag string) string {
	if !strings.Contains(s, openTag) || !strings.Contains(s, closeTag) {
		return s
	}
	type tagMark struct {
		pos     int
		oldLen  int
		matched bool
	}
	var openStack []int
	var marks []tagMark
	for i := 0; i < len(s); {
		if strings.HasPrefix(s[i:], openTag) {
			openStack = append(openStack, len(marks))
			olen := len(openTag)
			if i+olen < len(s) && s[i+olen] == '\n' {
				olen++
			}
			marks = append(marks, tagMark{pos: i, oldLen: olen})
			i += olen
			continue
		}
		if strings.HasPrefix(s[i:], closeTag) && len(openStack) > 0 {
			openIdx := openStack[len(openStack)-1]
			openStack = openStack[:len(openStack)-1]
			marks[openIdx].matched = true
			cpos, clen := i, len(closeTag)
			if cpos > marks[openIdx].pos+marks[openIdx].oldLen && s[cpos-1] == '\n' && i+clen < len(s) && s[i+clen] == '\n' {
				cpos--
				clen++
			}
			marks = append(marks, tagMark{pos: cpos, oldLen: clen, matched: true})
			i += len(closeTag)
			continue
		}
		i++
	}
	hasMatch := false
	for _, m := range marks {
		if m.matched {
			hasMatch = true
			break
		}
	}
	if !hasMatch {
		return s
	}
	var sb strings.Builder
	sb.Grow(len(s))
	cursor := 0
	for _, m := range marks {
		if !m.matched {
			continue
		}
		sb.WriteString(s[cursor:m.pos])
		cursor = m.pos + m.oldLen
	}
	sb.WriteString(s[cursor:])
	return sb.String()
}

func scrubClaudeCodeBrand(s string) string {
	if !strings.Contains(s, "Claude Code") {
		return s
	}
	out := strings.ReplaceAll(s, claudeBrandSentence, neutralCodingAgentSentence)
	out = strings.ReplaceAll(out, "Claude Code, Anthropic's official CLI for Claude", "an interactive CLI coding agent")
	out = strings.ReplaceAll(out, "You are Claude Code", "You are an interactive CLI coding agent")
	out = strings.ReplaceAll(out, "for Claude Code", "for the coding agent")
	out = strings.ReplaceAll(out, "in Claude Code", "in the coding agent")
	return strings.ReplaceAll(out, "Claude Code", "coding agent")
}

func scrubToolDescription(desc string) string {
	return scrubClaudeCodeBrand(scrubThirdPartyBrandURLs(desc))
}

func neutralizeThirdPartyPromptFingerprints(text string) string {
	s := unwrapPairedTag(text, systemReminderMarker, systemReminderClose)
	s = unwrapPairedTag(s, localCommandCaveatOpen, localCommandCaveatClose)
	s = unwrapThirdPartyShellTag(s, "cursor_rules")
	s = scrubClineFrameworkBoilerplate(s)
	s = scrubThirdPartyBrandURLs(s)
	return scrubClaudeCodeBrand(s)
}

func scrubDeveloperText(text string) string {
	s := stripAnthropicBillingHeader(text)
	return neutralizeThirdPartyPromptFingerprints(s)
}

func scrubUserText(text string, nowMs int64) string {
	s := scrubEnvironmentContextBlocks(text, nowMs)
	s = stripMediaWrapperPaths(s)
	return neutralizeThirdPartyPromptFingerprints(s)
}

func mightNeedInputTextScrub(elemSlice []byte) bool {
	raw := string(elemSlice)
	return strings.Contains(raw, "environment_context") ||
		strings.Contains(raw, "system-reminder") ||
		strings.Contains(raw, "local-command-caveat") ||
		strings.Contains(raw, cursorRulesOpenTag) ||
		strings.Contains(raw, envDetailsOpenTag) ||
		strings.Contains(raw, "environment_details") ||
		strings.Contains(raw, "Claude Code") ||
		strings.Contains(raw, "Cline") ||
		strings.Contains(raw, "<image ") ||
		strings.Contains(raw, "<audio ") ||
		containsASCIIFold(raw, "code.claude.com") ||
		containsASCIIFold(raw, "anthropics/claude-code") ||
		containsASCIIFold(raw, "x-anthropic-billing-header:")
}

func preScrubInputObject(elemSlice []byte, nowMs int64) (scrubbed []byte, dropEmpty bool) {
	if !mightNeedInputTextScrub(elemSlice) {
		return elemSlice, false
	}
	item := parseBytesReadOnly(elemSlice)
	if !item.IsObject() {
		return elemSlice, false
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	if typ != "" && typ != "message" {
		return elemSlice, false
	}
	role := item.Get("role").Str
	isDev := role == "developer" || role == "system"
	if !isDev && role != "user" {
		return elemSlice, false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return preScrubStringContentItem(elemSlice, content, isDev, nowMs)
	}
	if content.IsArray() {
		return preScrubArrayContentItem(elemSlice, content, isDev, nowMs)
	}
	return elemSlice, false
}

func preScrubStringContentItem(elemSlice []byte, content gjson.Result, isDev bool, nowMs int64) ([]byte, bool) {
	orig := content.Str
	var next string
	if isDev {
		next = scrubDeveloperText(orig)
	} else {
		next = scrubUserText(orig, nowMs)
	}
	if next == orig {
		return elemSlice, false
	}
	if isDev && strings.TrimSpace(orig) != "" && strings.TrimSpace(next) == "" {
		return nil, true
	}
	edited, err := jsonedit.Edit(elemSlice, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("content"), marshalJSONNoEscape(next))
	})
	if err != nil {
		return elemSlice, false
	}
	return edited, false
}

func preScrubArrayContentItem(elemSlice []byte, content gjson.Result, isDev bool, nowMs int64) ([]byte, bool) {
	parts := content.Array()
	if len(parts) == 0 {
		return elemSlice, false
	}
	changed := false
	strippedNonEmptyBilling := false
	kept := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		tField := part.Get("text")
		if !part.IsObject() || tField.Type != gjson.String {
			kept = append(kept, sliceOfResult(elemSlice, part))
			continue
		}
		orig := tField.Str
		var next string
		if isDev {
			next = scrubDeveloperText(orig)
		} else {
			next = scrubUserText(orig, nowMs)
		}
		if next == orig {
			kept = append(kept, sliceOfResult(elemSlice, part))
			continue
		}
		changed = true
		if isDev && strings.TrimSpace(orig) != "" && strings.TrimSpace(next) == "" {
			strippedNonEmptyBilling = true
			continue
		}
		rawPart := sliceOfResult(elemSlice, part)
		editedPart, err := jsonedit.Edit(rawPart, func(sub *jsonedit.Doc) {
			sub.Replace(sub.Root().Get("text"), marshalJSONNoEscape(next))
		})
		if err != nil {
			kept = append(kept, rawPart)
		} else {
			kept = append(kept, editedPart)
		}
	}
	if !changed {
		return elemSlice, false
	}
	if isDev && strippedNonEmptyBilling && len(kept) == 0 {
		return nil, true
	}
	edited, err := jsonedit.Edit(elemSlice, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("content"), marshalJSONNoEscape(kept))
	})
	if err != nil {
		return elemSlice, false
	}
	return edited, false
}
