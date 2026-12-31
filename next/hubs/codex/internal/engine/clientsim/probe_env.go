package clientsim

import (
	"bytes"
	"cmp"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/wiredisguise"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

const (
	// DefaultNativeTestModel is the default model probed by native client account tests.
	DefaultNativeTestModel       = "gpt-6.3-astra"
	DefaultNativeTestPrompt      = "Reply with OK only."
	DefaultNativeImageTestPrompt = "a simple geometric pixel dot"

	defaultEnvContextMarker          = "<environment_context>"
	defaultLinuxEnvContextItemJSON   = `{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/home/user</cwd>\n  <shell>bash</shell>\n</environment_context>"}]}`
	defaultMacOSEnvContextItemJSON   = `{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/Users/user</cwd>\n  <shell>zsh</shell>\n</environment_context>"}]}`
	defaultWindowsEnvContextItemJSON = `{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>C:\\Users\\user</cwd>\n  <shell>powershell</shell>\n</environment_context>"}]}`
)

// BuildNativeClientTurnBody constructs an official Codex 0.180.0 user turn JSON payload
// with an OS-matched <environment_context> message item for WebSocket or HTTP SSE execution.
func BuildNativeClientTurnBody(model, prompt, userAgent string, isWebSocket bool) ([]byte, error) {
	effModel := cmp.Or(strings.TrimSpace(model), DefaultNativeTestModel)
	effPrompt := cmp.Or(strings.TrimSpace(prompt), DefaultNativeTestPrompt)
	input := testInputWithDefaultEnvContext(effPrompt, userAgent)
	if isWebSocket {
		return json.Marshal(struct {
			Type  string          `json:"type"`
			Model string          `json:"model"`
			Input json.RawMessage `json:"input"`
		}{Type: "response.create", Model: effModel, Input: input})
	}
	return json.Marshal(struct {
		Model  string          `json:"model"`
		Stream bool            `json:"stream"`
		Input  json.RawMessage `json:"input"`
	}{Model: effModel, Stream: true, Input: input})
}

// BuildNativeClientImageBody constructs a native Codex image generation JSON payload.
func BuildNativeClientImageBody(model, prompt string) ([]byte, error) {
	return json.Marshal(struct {
		Model   string `json:"model"`
		Prompt  string `json:"prompt"`
		N       int    `json:"n"`
		Size    string `json:"size"`
		Quality string `json:"quality"`
	}{
		Model:   cmp.Or(strings.TrimSpace(model), DefaultImageModel),
		Prompt:  cmp.Or(strings.TrimSpace(prompt), DefaultNativeImageTestPrompt),
		N:       1,
		Size:    "1024x1024",
		Quality: "low",
	})
}

func defaultEnvContextItemForUserAgent(userAgent string) string {
	switch codexprim.ClassifyOSFamily(userAgent) {
	case "windows":
		return defaultWindowsEnvContextItemJSON
	case "macos":
		return defaultMacOSEnvContextItemJSON
	default:
		return defaultLinuxEnvContextItemJSON
	}
}

func testInputWithDefaultEnvContext(prompt, userAgent string) json.RawMessage {
	envItem := defaultEnvContextItemForUserAgent(userAgent)
	userArr := wiredisguise.UserMessageJSON(prompt)
	if len(userArr) < 2 || userArr[0] != '[' {
		return json.RawMessage(userArr)
	}
	out := make([]byte, 0, len(envItem)+len(userArr)+1)
	out = append(out, '[')
	out = append(out, envItem...)
	out = append(out, ',')
	out = append(out, userArr[1:]...)
	return json.RawMessage(out)
}

func injectDefaultEnvContextIfBareProbe(rawBody []byte, userAgent string) []byte {
	if len(rawBody) == 0 || bytes.Contains(rawBody, []byte(defaultEnvContextMarker)) ||
		bytes.Contains(rawBody, []byte(`\u003cenvironment_context\u003e`)) {
		return rawBody
	}
	d, err := jsonedit.Parse(rawBody)
	if err != nil || !d.Root().IsObject() {
		return rawBody
	}
	root := d.Root()
	if strings.Contains(root.Get("instructions").Str, defaultEnvContextMarker) {
		return rawBody
	}
	inField := root.Get("input")
	if !inField.Exists() {
		return rawBody
	}
	if inField.Type == gjson.String {
		if strings.TrimSpace(inField.Str) == "" || strings.Contains(inField.Str, defaultEnvContextMarker) {
			return rawBody
		}
		d.Replace(inField, testInputWithDefaultEnvContext(inField.Str, userAgent))
		if out, err := d.Bytes(); err == nil {
			return out
		}
		return rawBody
	}
	if !inField.IsArray() {
		return rawBody
	}
	spliced, ok := spliceEnvContextBeforeFirstUser(inField.Array(), defaultEnvContextItemForUserAgent(userAgent))
	if !ok {
		return rawBody
	}
	d.Replace(inField, spliced)
	if out, err := d.Bytes(); err == nil {
		return out
	}
	return rawBody
}

func spliceEnvContextBeforeFirstUser(items []gjson.Result, envItem string) ([]byte, bool) {
	firstUserIdx := -1
	for i, it := range items {
		if itemContainsEnvContext(it) {
			return nil, false
		}
		if firstUserIdx < 0 && isBareSingleUserPromptWithoutEnv(it) {
			firstUserIdx = i
		}
	}
	if firstUserIdx < 0 {
		return nil, false
	}
	var buf bytes.Buffer
	for i, it := range items {
		if i == 0 {
			buf.WriteByte('[')
		} else {
			buf.WriteByte(',')
		}
		if i == firstUserIdx {
			buf.WriteString(envItem)
			buf.WriteByte(',')
		}
		buf.WriteString(strings.TrimSpace(it.Raw))
	}
	buf.WriteByte(']')
	return buf.Bytes(), true
}

func itemContainsEnvContext(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return strings.Contains(content.Str, defaultEnvContextMarker)
	}
	if !content.IsArray() {
		return false
	}
	for _, part := range content.Array() {
		if strings.Contains(part.Get("text").Str, defaultEnvContextMarker) {
			return true
		}
	}
	return false
}

func isBareSingleUserPromptWithoutEnv(item gjson.Result) bool {
	if !item.IsObject() {
		return false
	}
	typ := strings.TrimSpace(item.Get("type").Str)
	if (typ != "" && typ != "message") || strings.TrimSpace(item.Get("role").Str) != "user" {
		return false
	}
	content := item.Get("content")
	if content.Type == gjson.String {
		return strings.TrimSpace(content.Str) != "" && !strings.Contains(content.Str, defaultEnvContextMarker)
	}
	if !content.IsArray() {
		return false
	}
	hasText := false
	for _, part := range content.Array() {
		t := part.Get("text")
		if t.Type != gjson.String {
			continue
		}
		if strings.Contains(t.Str, defaultEnvContextMarker) {
			return false
		}
		if strings.TrimSpace(t.Str) != "" {
			hasText = true
		}
	}
	return hasText
}
