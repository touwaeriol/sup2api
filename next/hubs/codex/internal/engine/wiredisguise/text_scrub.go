package wiredisguise

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// officialInstructionOpenings are the openings of the official base instructions, except for "You are Codex", which goes on
// in several ways.
var officialInstructionOpenings = [...]string{
	"You are a coding agent running in the Codex",
	"You are GPT-5.1 running in the Codex CLI, a terminal-based coding assistant.",
	"You are GPT-5.2 running in the Codex CLI, a terminal-based coding assistant.",
}

// isOfficialCodexBaseInstructions reports whether text begins with an official
// built-in Codex base prompt template rather than custom instructions.
func isOfficialCodexBaseInstructions(text string) bool {
	trimmed := trimLeadingASCIIWhitespace(text)
	for _, opening := range officialInstructionOpenings {
		if strings.HasPrefix(trimmed, opening) {
			return true
		}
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

// scrubMessageEnvContext normalizes the <environment_context> blocks of an official user message. All other text goes out
// as sent, local paths included. Never called on third-party text.
func scrubMessageEnvContext(elemSlice []byte, clock envClock) []byte {
	if !bytes.Contains(elemSlice, []byte("environment_context")) {
		return elemSlice
	}
	item := parseBytesReadOnly(elemSlice)
	typ := strings.TrimSpace(item.Get("type").Str)
	if (typ != "" && typ != "message") || item.Get("role").Str != "user" {
		return elemSlice
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return scrubStringContent(elemSlice, content, clock)
	}
	if content.IsArray() {
		return scrubArrayContent(elemSlice, content, clock)
	}
	return elemSlice
}

func scrubStringContent(elemSlice []byte, content gjson.Result, clock envClock) []byte {
	orig := content.Str
	next := scrubEnvironmentContextBlocks(orig, clock)
	if next == orig {
		return elemSlice
	}
	edited, err := jsonedit.Edit(elemSlice, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("content"), marshalJSONNoEscape(next))
	})
	if err != nil {
		return elemSlice
	}
	return edited
}

func scrubArrayContent(elemSlice []byte, content gjson.Result, clock envClock) []byte {
	parts := content.Array()
	if len(parts) == 0 {
		return elemSlice
	}
	changed := false
	kept := make([]json.RawMessage, 0, len(parts))
	for _, part := range parts {
		editedPart, didChange := scrubContentPart(elemSlice, part, clock)
		if didChange {
			changed = true
		}
		kept = append(kept, editedPart)
	}
	if !changed {
		return elemSlice
	}
	edited, err := jsonedit.Edit(elemSlice, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("content"), marshalJSONNoEscape(kept))
	})
	if err != nil {
		return elemSlice
	}
	return edited
}

func scrubContentPart(elemSlice []byte, part gjson.Result, clock envClock) (json.RawMessage, bool) {
	rawPart := sliceOfResult(elemSlice, part)
	tField := part.Get("text")
	if !part.IsObject() || tField.Type != gjson.String {
		return rawPart, false
	}
	orig := tField.Str
	next := scrubEnvironmentContextBlocks(orig, clock)
	if next == orig {
		return rawPart, false
	}
	editedPart, err := jsonedit.Edit(rawPart, func(sub *jsonedit.Doc) {
		sub.Replace(sub.Root().Get("text"), marshalJSONNoEscape(next))
	})
	if err != nil {
		return rawPart, false
	}
	return editedPart, true
}
