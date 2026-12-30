package wiredisguise

import (
	"strings"

	"github.com/tidwall/gjson"
)

// inboundBodyCues holds conservative read-only facts scanned from the inbound request body
// so outbound x-codex-turn-metadata aligns workspace_kind and sandbox_mode with body contents
// without mutating downstream <cwd>/<shell> or injecting fake model.base_instructions.
type inboundBodyCues struct {
	hasWorkspaceCue bool
	bodySandboxMode string
}

func scanInboundBodyCues(root gjson.Result) inboundBodyCues {
	var cues inboundBodyCues
	if !root.IsObject() {
		return cues
	}
	if instr := root.Get("instructions"); instr.Type == gjson.String && instr.Str != "" {
		scanTextForBodyCues(instr.Str, &cues)
	}
	in := root.Get("input")
	switch {
	case in.Type == gjson.String:
		scanTextForBodyCues(in.Str, &cues)
	case in.IsObject():
		scanItemForBodyCues(in, &cues)
	case in.IsArray():
		in.ForEach(func(_, item gjson.Result) bool {
			scanItemForBodyCues(item, &cues)
			return true
		})
	}
	return cues
}

func scanItemForBodyCues(item gjson.Result, cues *inboundBodyCues) {
	if !item.IsObject() {
		return
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	if typ != "" && typ != "message" {
		return
	}
	switch item.Get("role").Str {
	case "developer", "system", "user":
	default:
		return
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		scanTextForBodyCues(content.Str, cues)
		return
	}
	if content.IsArray() {
		content.ForEach(func(_, part gjson.Result) bool {
			if t := part.Get("text"); t.Type == gjson.String && t.Str != "" {
				scanTextForBodyCues(t.Str, cues)
			}
			return true
		})
	}
}

func scanTextForBodyCues(text string, cues *inboundBodyCues) {
	if !cues.hasWorkspaceCue && (strings.Contains(text, "AGENTS.md") || hasNonEmptyCwdTag(text)) {
		cues.hasWorkspaceCue = true
	}
	if mode := extractPermissionsSandboxMode(text); mode != "" {
		cues.bodySandboxMode = mode
	}
	if mode := extractFilesystemSandboxMode(text); mode != "" {
		cues.bodySandboxMode = mode
	}
}

func hasNonEmptyCwdTag(text string) bool {
	if !strings.Contains(text, "<cwd") {
		return false
	}
	const closeLit = "</cwd>"
	for from := 0; from < len(text); {
		tagStart, tagEnd, ok := findEnvTagSpan(text, "cwd", from)
		if !ok {
			return false
		}
		span := text[tagStart:tagEnd]
		gt := strings.IndexByte(span, '>')
		if gt >= 0 && strings.HasSuffix(span, closeLit) && gt+1 <= len(span)-len(closeLit) {
			if strings.TrimSpace(span[gt+1:len(span)-len(closeLit)]) != "" {
				return true
			}
		}
		from = tagEnd
	}
	return false
}

func extractPermissionsSandboxMode(text string) string {
	if !strings.Contains(text, permissionsInstructionsMarker) {
		return ""
	}
	const closeLit = "</permissions instructions>"
	var found string
	rest := text
	for {
		idx := strings.Index(rest, permissionsInstructionsMarker)
		if idx < 0 {
			return found
		}
		after := rest[idx+len(permissionsInstructionsMarker):]
		span := after
		if end := strings.Index(after, closeLit); end >= 0 {
			span = after[:end]
			rest = after[end+len(closeLit):]
		} else {
			rest = ""
		}
		if m := classifyDeclaredSandboxMode(span, false); m != "" {
			found = m
		}
		if rest == "" {
			return found
		}
	}
}

func extractFilesystemSandboxMode(text string) string {
	if !strings.Contains(text, "<filesystem") {
		return ""
	}
	var found string
	for from := 0; from < len(text); {
		tagStart, tagEnd, ok := findEnvTagSpan(text, "filesystem", from)
		if !ok {
			return found
		}
		if m := classifyDeclaredSandboxMode(text[tagStart:tagEnd], true); m != "" {
			found = m
		}
		from = tagEnd
	}
	return found
}

func classifyDeclaredSandboxMode(span string, allowXMLProfile bool) string {
	switch {
	case strings.Contains(span, "danger-full-access"):
		return "danger-full-access"
	case strings.Contains(span, "workspace-write"):
		return "workspace-write"
	case strings.Contains(span, "read-only"):
		return "read-only"
	}
	if !allowXMLProfile {
		return ""
	}
	switch {
	case strings.Contains(span, `type="disabled"`) || strings.Contains(span, `type="unrestricted"`):
		return "danger-full-access"
	case strings.Contains(span, `access="write"`):
		return "workspace-write"
	case strings.Contains(span, `type="restricted"`) || strings.Contains(span, `access="read"`):
		return "read-only"
	default:
		return ""
	}
}
