package httpapi

import (
	"bytes"
	"cmp"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/tidwall/gjson"
)

const claudeSubagentPromptMarker = "You are an agent for Claude Code."

var wsClaudeSubagentSignatures = [...]string{
	"you are an agent for claude code",
	"you are an agent for the coding agent",
	"you are a subagent",
	"running as a subagent",
	"command execution specialist",
	"file search specialist",
	"software architect and planning specialist",
	"codebase exploration specialist",
	"general-purpose agent",
	"spawned subagent",
}

type wsAnchorItem struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type wsInitSeedPayload struct {
	Type               string            `json:"type,omitempty"`
	Model              string            `json:"model,omitempty"`
	ServiceTier        json.RawMessage   `json:"service_tier,omitempty"` // any type: the engine judges it
	PromptCacheKey     string            `json:"prompt_cache_key,omitempty"`
	PreviousResponseID string            `json:"previous_response_id,omitempty"`
	ConversationID     string            `json:"conversation_id,omitempty"`
	Conversation       json.RawMessage   `json:"conversation,omitempty"`
	User               string            `json:"user,omitempty"`
	MetadataUserID     string            `json:"metadata_user_id,omitempty"`
	Metadata           map[string]string `json:"metadata,omitempty"`
	Generate           *bool             `json:"generate,omitempty"`
	Reasoning          json.RawMessage   `json:"reasoning,omitempty"`
	ReasoningEffort    string            `json:"reasoning_effort,omitempty"`
	HasTurnInput       *bool             `json:"has_turn_input,omitempty"`
	InstructionsSample string            `json:"instructions_sample,omitempty"`
	LeadingAnchorItems []wsAnchorItem    `json:"leading_anchor_items,omitempty"`
	FirstUserSample    string            `json:"first_user_sample,omitempty"`
	FirstUserText      string            `json:"first_user_text,omitempty"`
	UserTurnTexts      []string          `json:"user_turn_texts,omitempty"`
	HasHistory         bool              `json:"has_history,omitempty"`
	HasTools           bool              `json:"has_tools,omitempty"`
	ClaudeTaskSubagent bool              `json:"claude_task_subagent,omitempty"`
	ClientMetadata     json.RawMessage   `json:"client_metadata,omitempty"`
}

func buildSyntheticWSInitPayload(encoded string) ([]byte, error) {
	decoded, err := decodeBase64Flexible(encoded)
	if err != nil {
		return nil, errors.New("WebSocket initialization header is not valid base64url / WebSocket 初始化头编码格式无效")
	}
	trimmed := bytes.TrimSpace(decoded)
	if len(trimmed) == 0 || !gjson.ValidBytes(trimmed) || !gjson.ParseBytes(trimmed).IsObject() {
		return nil, errors.New("WebSocket initialization payload must decode to a JSON object / WebSocket 初始化载荷必须是 JSON 对象")
	}
	root := gjson.ParseBytes(trimmed)
	var seed wsInitSeedPayload
	if err := unmarshalWSInitSeed(trimmed, root, &seed); err != nil {
		return nil, errors.New("WebSocket initialization payload contains invalid field types / WebSocket 初始化载荷字段类型无效")
	}
	if !hasMeaningfulWSInitSeed(seed, root) {
		return nil, nil
	}

	if seedType := strings.TrimSpace(seed.Type); seedType != "" && seedType != "response.create" {
		return nil, errors.New("WebSocket initialization event type must be response.create / WebSocket 初始化事件类型无效")
	}
	doc := make(map[string]any, 18)
	doc["type"] = "response.create"
	putNonEmptyString(doc, "model", seed.Model)
	putNonNullRawJSON(doc, "service_tier", seed.ServiceTier)
	putNonEmptyString(doc, "prompt_cache_key", seed.PromptCacheKey)
	putNonEmptyString(doc, "previous_response_id", seed.PreviousResponseID)
	putNonEmptyString(doc, "conversation_id", seed.ConversationID)
	putNonNullRawJSON(doc, "conversation", seed.Conversation)
	putNonEmptyString(doc, "user", seed.User)
	applyWSInitMetadata(doc, seed, root)
	if seed.Generate != nil {
		doc["generate"] = *seed.Generate
	}
	putNonNullRawJSON(doc, "reasoning", seed.Reasoning)
	if _, hasReasoningObj := doc["reasoning"]; !hasReasoningObj {
		putNonEmptyString(doc, "reasoning_effort", seed.ReasoningEffort)
	}
	putNonNullRawJSON(doc, "client_metadata", seed.ClientMetadata)

	applyWSInitInstructionsAndTools(doc, seed, root)
	doc["input"] = buildWSInitInput(seed, root)
	return json.Marshal(doc)
}

func unmarshalWSInitSeed(trimmed []byte, root gjson.Result, dst *wsInitSeedPayload) error {
	if rawMeta := root.Get("metadata"); rawMeta.IsObject() {
		// Allow non-string metadata values in raw JSON without failing strict map[string]string decode.
		var generic map[string]any
		if err := json.Unmarshal(trimmed, &generic); err != nil {
			return err
		}
		delete(generic, "metadata")
		sanitized, err := json.Marshal(generic)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(sanitized, dst); err != nil {
			return err
		}
		dst.Metadata = extractStringMetadata(rawMeta)
		return nil
	}
	return json.Unmarshal(trimmed, dst)
}

func extractStringMetadata(rawMeta gjson.Result) map[string]string {
	out := make(map[string]string, 4)
	rawMeta.ForEach(func(k, v gjson.Result) bool {
		if v.Type == gjson.String {
			if ck, cv := strings.TrimSpace(k.Str), strings.TrimSpace(v.Str); ck != "" && cv != "" {
				out[ck] = cv
			}
		}
		return true
	})
	if len(out) == 0 {
		return nil
	}
	return out
}

func applyWSInitMetadata(doc map[string]any, seed wsInitSeedPayload, root gjson.Result) {
	merged := make(map[string]string, len(seed.Metadata)+1)
	for k, v := range seed.Metadata {
		if ck, cv := strings.TrimSpace(k), strings.TrimSpace(v); ck != "" && cv != "" {
			merged[ck] = cv
		}
	}
	if muid := strings.TrimSpace(seed.MetadataUserID); muid != "" && merged["user_id"] == "" {
		merged["user_id"] = muid
	}
	if len(merged) > 0 {
		doc["metadata"] = merged
		return
	}
	if rawMeta := root.Get("metadata"); rawMeta.IsObject() {
		doc["metadata"] = json.RawMessage(rawMeta.Raw)
	}
}

func hasMeaningfulWSInitSeed(seed wsInitSeedPayload, root gjson.Result) bool {
	if strings.TrimSpace(seed.Model) != "" ||
		strings.TrimSpace(seed.InstructionsSample) != "" ||
		strings.TrimSpace(root.Get("instructions").Str) != "" ||
		strings.TrimSpace(seed.FirstUserText) != "" ||
		strings.TrimSpace(seed.FirstUserSample) != "" ||
		len(seed.UserTurnTexts) > 0 ||
		len(seed.LeadingAnchorItems) > 0 {
		return true
	}
	if seed.Generate != nil || seed.HasTurnInput != nil || seed.HasHistory || seed.ClaudeTaskSubagent || seed.HasTools {
		return true
	}
	if strings.TrimSpace(seed.PromptCacheKey) != "" ||
		strings.TrimSpace(seed.PreviousResponseID) != "" ||
		strings.TrimSpace(seed.ConversationID) != "" ||
		strings.TrimSpace(seed.User) != "" ||
		strings.TrimSpace(seed.MetadataUserID) != "" ||
		len(seed.Metadata) > 0 ||
		len(bytes.TrimSpace(seed.Conversation)) > 0 ||
		len(bytes.TrimSpace(seed.ClientMetadata)) > 0 ||
		root.Get("input").Exists() ||
		root.Get("tools").IsArray() {
		return true
	}
	return false
}

func putNonEmptyString(dst map[string]any, key, raw string) {
	if val := strings.TrimSpace(raw); val != "" {
		dst[key] = val
	}
}

func putNonNullRawJSON(dst map[string]any, key string, raw json.RawMessage) {
	clean := bytes.TrimSpace(raw)
	if len(clean) > 0 && !bytes.Equal(clean, []byte("null")) {
		dst[key] = json.RawMessage(clean)
	}
}

func applyWSInitInstructionsAndTools(doc map[string]any, seed wsInitSeedPayload, root gjson.Result) {
	instr := seed.InstructionsSample
	if instr == "" {
		instr = root.Get("instructions").Str
	}
	if seed.ClaudeTaskSubagent {
		if !containsClaudeSubagentSignature(instr) {
			if strings.TrimSpace(instr) == "" {
				instr = claudeSubagentPromptMarker
			} else {
				instr = claudeSubagentPromptMarker + "\n" + instr
			}
		}
		// Preserve explicit tools if present, otherwise emit a worker placeholder so
		// handshake slot correlation derives an isolated cc_sub:* root user session key.
		if rawTools := root.Get("tools"); rawTools.IsArray() {
			doc["tools"] = json.RawMessage(rawTools.Raw)
		} else {
			doc["tools"] = []map[string]string{{"type": "function", "name": "Read"}}
		}
	} else if rawTools := root.Get("tools"); rawTools.IsArray() {
		doc["tools"] = json.RawMessage(rawTools.Raw)
	} else if seed.HasTools {
		doc["tools"] = []map[string]any{{
			"type":       "function",
			"name":       "workspace_tool",
			"parameters": map[string]any{"type": "object"},
		}}
	}
	if instr != "" {
		doc["instructions"] = instr
	}
}

func containsClaudeSubagentSignature(instr string) bool {
	lower := strings.ToLower(instr)
	for _, sig := range wsClaudeSubagentSignatures {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

func buildWSInitInput(seed wsInitSeedPayload, root gjson.Result) any {
	isNoInput := (seed.Generate != nil && !*seed.Generate) || (seed.HasTurnInput != nil && !*seed.HasTurnInput)
	if isNoInput {
		return []any{}
	}
	hasStructured := len(seed.LeadingAnchorItems) > 0 ||
		len(seed.UserTurnTexts) > 0 ||
		seed.FirstUserText != "" ||
		seed.FirstUserSample != ""
	if !hasStructured && seed.HasTurnInput == nil && root.Get("input").Exists() {
		return json.RawMessage(root.Get("input").Raw)
	}

	items := make([]map[string]any, 0, len(seed.LeadingAnchorItems)+max(len(seed.UserTurnTexts), 1))
	for _, anchor := range seed.LeadingAnchorItems {
		role := strings.ToLower(strings.TrimSpace(anchor.Role))
		if (role == "developer" || role == "system") && anchor.Text != "" {
			items = append(items, buildWSInitMessageItem(role, anchor.Text))
		}
	}

	addedUser := 0
	for _, txt := range seed.UserTurnTexts {
		if txt != "" {
			items = append(items, buildWSInitMessageItem("user", txt))
			addedUser++
		}
	}
	if addedUser == 0 {
		if first := cmp.Or(seed.FirstUserText, seed.FirstUserSample); first != "" {
			items = append(items, buildWSInitMessageItem("user", first))
			addedUser++
		}
	}
	if len(items) == 0 && ((seed.HasTurnInput != nil && *seed.HasTurnInput) || (seed.Generate != nil && *seed.Generate)) {
		items = append(items, buildWSInitMessageItem("user", "__ws_turn__"))
		addedUser++
	}
	if seed.HasHistory && addedUser <= 1 {
		if len(items) == 0 {
			items = append(items, buildWSInitMessageItem("user", "__ws_hist_turn__"))
		}
		items = append(items, map[string]any{
			"type":    "message",
			"role":    "assistant",
			"content": []map[string]string{{"type": "output_text", "text": "ok"}},
		})
	}
	return items
}

func buildWSInitMessageItem(role, text string) map[string]any {
	return map[string]any{
		"type": "message",
		"role": role,
		"content": []map[string]string{
			{"type": "input_text", "text": text},
		},
	}
}

func decodeBase64Flexible(raw string) ([]byte, error) {
	clean := strings.TrimSpace(raw)
	for _, enc := range []*base64.Encoding{
		base64.RawURLEncoding,
		base64.URLEncoding,
		base64.RawStdEncoding,
		base64.StdEncoding,
	} {
		if b, err := enc.DecodeString(clean); err == nil {
			return b, nil
		}
	}
	return nil, errors.New("invalid base64 payload")
}
