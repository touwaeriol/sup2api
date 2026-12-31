package codex

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/plugins/codex/internal/codexprim"
)

const (
	maxWSShortTokenBytes = 64
	maxWSScalarIDBytes   = 256
	maxWSInlineJSONBytes = 256
	maxWSSampleBytes     = 1024
	maxWSClientMetaBytes = 2048
	maxWSSeedJSONBytes   = 2500
	maxWSLeadingAnchors  = 8
)

type wsAnchorItem struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type wsInitSeed struct {
	Type               string            `json:"type,omitempty"`
	Model              string            `json:"model,omitempty"`
	ServiceTier        json.RawMessage   `json:"service_tier,omitempty"` // any type: the hub judges it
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
	UserTurnTexts      []string          `json:"user_turn_texts,omitempty"`
	HasTools           bool              `json:"has_tools,omitempty"`
	ClaudeTaskSubagent bool              `json:"claude_task_subagent,omitempty"`
	ClientMetadata     json.RawMessage   `json:"client_metadata,omitempty"`
}

var preservedMetadataKeys = [...]string{
	"user_id",
	"session_id",
	"conversation_id",
	"thread_id",
}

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

func encodeWSInitHeader(bodyBytes []byte, root gjson.Result, effModel string, inboundHeaders map[string]string) string {
	seed := wsInitSeed{
		Type:  "response.create",
		Model: utf8Prefix(strings.TrimSpace(effModel), maxWSScalarIDBytes),
	}
	if root.IsObject() {
		populateWSInitSeed(&seed, bodyBytes, root, inboundHeaders)
	}
	raw := marshalBoundedWSInitSeed(&seed, effModel)
	return base64.RawURLEncoding.EncodeToString(raw)
}

func marshalBoundedWSInitSeed(seed *wsInitSeed, effModel string) []byte {
	if raw, ok := tryMarshalBoundedSeed(seed); ok {
		return raw
	}
	for _, limit := range []int{256, 96} {
		trimWSSeedSamples(seed, limit)
		if raw, ok := tryMarshalBoundedSeed(seed); ok {
			return raw
		}
	}
	seed.ClientMetadata = compactWSClientMetadata(seed.ClientMetadata)
	if raw, ok := tryMarshalBoundedSeed(seed); ok {
		return raw
	}
	seed.ClientMetadata = nil
	if raw, ok := tryMarshalBoundedSeed(seed); ok {
		return raw
	}
	seed.UserTurnTexts = capUserTurnTexts(seed.UserTurnTexts, 4)
	if len(seed.LeadingAnchorItems) > 4 {
		seed.LeadingAnchorItems = seed.LeadingAnchorItems[:4]
	}
	trimWSSeedSamples(seed, 64)
	if raw, ok := tryMarshalBoundedSeed(seed); ok {
		return raw
	}
	seed.Conversation = nil
	seed.Reasoning = nil
	seed.Metadata = nil
	seed.UserTurnTexts = capUserTurnTexts(seed.UserTurnTexts, 2)
	if len(seed.LeadingAnchorItems) > 2 {
		seed.LeadingAnchorItems = seed.LeadingAnchorItems[:2]
	}
	trimWSSeedSamples(seed, 48)
	if raw, ok := tryMarshalBoundedSeed(seed); ok {
		return raw
	}
	shrinkWSSeedScalarsToFloor(seed)
	if raw, ok := tryMarshalBoundedSeed(seed); ok {
		return raw
	}
	raw, _ := json.Marshal(wsInitSeed{
		Type:               "response.create",
		Model:              utf8Prefix(strings.TrimSpace(effModel), maxWSScalarIDBytes),
		ServiceTier:        seed.ServiceTier,
		HasTurnInput:       seed.HasTurnInput,
		HasTools:           seed.HasTools,
		ClaudeTaskSubagent: seed.ClaudeTaskSubagent,
	})
	return raw
}

func populateWSInitSeed(seed *wsInitSeed, bodyBytes []byte, root gjson.Result, inboundHeaders map[string]string) {
	seed.Type = utf8Prefix(cmp.Or(strings.TrimSpace(root.Get("type").Str), "response.create"), maxWSShortTokenBytes)
	seed.ServiceTier = wsServiceTierSeed(root.Get("service_tier"))
	seed.PromptCacheKey = utf8Prefix(strings.TrimSpace(root.Get("prompt_cache_key").Str), maxWSScalarIDBytes)
	seed.PreviousResponseID = utf8Prefix(strings.TrimSpace(root.Get("previous_response_id").Str), maxWSScalarIDBytes)
	seed.ConversationID = utf8Prefix(strings.TrimSpace(root.Get("conversation_id").Str), maxWSScalarIDBytes)
	seed.User = utf8Prefix(strings.TrimSpace(root.Get("user").Str), maxWSScalarIDBytes)
	seed.MetadataUserID = utf8Prefix(strings.TrimSpace(root.Get("metadata.user_id").Str), maxWSScalarIDBytes)
	seed.Metadata = extractPreservedWSMetadata(root.Get("metadata"))
	if c := root.Get("conversation"); c.Exists() && c.Type != gjson.Null && len(c.Raw) <= maxWSInlineJSONBytes {
		seed.Conversation = json.RawMessage(strings.TrimSpace(c.Raw))
	}
	if gen := root.Get("generate"); gen.Type == gjson.True || gen.Type == gjson.False {
		v := gen.Bool()
		seed.Generate = &v
	}
	if r := root.Get("reasoning"); r.IsObject() && len(r.Raw) <= maxWSInlineJSONBytes {
		seed.Reasoning = json.RawMessage(strings.TrimSpace(r.Raw))
	}
	seed.ReasoningEffort = utf8Prefix(strings.TrimSpace(root.Get("reasoning_effort").Str), maxWSShortTokenBytes)
	if tools := root.Get("tools"); tools.IsArray() && len(tools.Array()) > 0 {
		seed.HasTools = true
	}
	instr := root.Get("instructions").Str
	seed.InstructionsSample = utf8Prefix(strings.TrimSpace(instr), maxWSSampleBytes)
	seed.HasTurnInput, seed.LeadingAnchorItems, seed.UserTurnTexts, seed.FirstUserSample =
		extractWSTurnInputSamples(root.Get("input"), bodyBytes)
	seed.ClaudeTaskSubagent = detectWSClaudeTaskSubagent(root, inboundHeaders)
	seed.ClientMetadata = scrubWSClientMetadata(root.Get("client_metadata"))
}

// wsServiceTierSeed carries the turn's tier to the hub, which refuses a bad one
// before it dials the upstream. A value too big for the seed is replaced by one
// the hub refuses for the same reason (not a string).
func wsServiceTierSeed(tier gjson.Result) json.RawMessage {
	switch {
	case !tier.Exists() || tier.Type == gjson.Null:
		return nil
	case tier.Type == gjson.String:
		text := utf8Prefix(strings.TrimSpace(tier.Str), maxWSShortTokenBytes)
		if text == "" {
			return nil
		}
		raw, _ := json.Marshal(text)
		return raw
	case tier.Type == gjson.JSON || len(tier.Raw) > maxWSShortTokenBytes:
		return json.RawMessage("0")
	default:
		return json.RawMessage(tier.Raw)
	}
}

func extractPreservedWSMetadata(meta gjson.Result) map[string]string {
	if !meta.IsObject() {
		return nil
	}
	out := make(map[string]string, len(preservedMetadataKeys))
	for _, k := range preservedMetadataKeys {
		if v := utf8Prefix(strings.TrimSpace(meta.Get(k).Str), maxWSScalarIDBytes); v != "" {
			out[k] = v
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func extractWSTurnInputSamples(in gjson.Result, bodyBytes []byte) (*bool, []wsAnchorItem, []string, string) {
	if !in.Exists() || in.Type == gjson.Null {
		has := false
		return &has, nil, nil, ""
	}
	if in.Type == gjson.String {
		rawTrimmed := strings.TrimSpace(in.Str)
		has := rawTrimmed != ""
		cleaned := cleanWSUserText(rawTrimmed)
		if cleaned == "" {
			if has {
				return &has, nil, nil, "__ws_body__:" + shortSHA256Hex(bodyBytes)
			}
			return &has, nil, nil, ""
		}
		sample := utf8Prefix(cleaned, maxWSSampleBytes)
		return &has, nil, []string{sample}, sample
	}
	has, anchors, userTurns := scanWSInputItems(in)
	firstSample := ""
	if len(userTurns) > 0 {
		firstSample = userTurns[0]
	} else if has && len(anchors) == 0 {
		firstSample = "__ws_body__:" + shortSHA256Hex(bodyBytes)
	}
	return &has, anchors, userTurns, firstSample
}

func scanWSInputItems(in gjson.Result) (bool, []wsAnchorItem, []string) {
	var items []gjson.Result
	switch {
	case in.IsObject():
		items = []gjson.Result{in}
	case in.IsArray():
		items = in.Array()
	default:
		return false, nil, nil
	}
	has := false
	seenFirstUser := false
	var anchors []wsAnchorItem
	var userTurns []string

	for _, it := range items {
		if !it.IsObject() {
			has = true
			continue
		}
		typ := strings.TrimSpace(it.Get("type").Str)
		if typ != "compaction_trigger" {
			has = true
		}
		if typ != "" && typ != "message" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(it.Get("role").Str))
		if !seenFirstUser && (role == "developer" || role == "system") {
			anchors = appendWSAnchorBounded(anchors, role, it.Get("content"))
			continue
		}
		if role == "user" {
			seenFirstUser = true
			userTurns = appendWSUserTurnIfNonEmpty(userTurns, it.Get("content"))
		}
	}
	return has, anchors, userTurns
}

func appendWSAnchorBounded(anchors []wsAnchorItem, role string, content gjson.Result) []wsAnchorItem {
	if len(anchors) >= maxWSLeadingAnchors {
		return anchors
	}
	txt := extractWSAnchorContentSample(content)
	if txt == "" {
		return anchors
	}
	return append(anchors, wsAnchorItem{Role: role, Text: txt})
}

func appendWSUserTurnIfNonEmpty(turns []string, content gjson.Result) []string {
	sample := extractCleanUserTurnSample(content)
	if sample == "" {
		return turns
	}
	return append(turns, sample)
}

func extractWSClaudeParentHeader(inboundHeaders map[string]string) string {
	return cmp.Or(
		codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-parent-agent-id"),
		codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-parent-session-id"),
	)
}

func detectWSClaudeTaskSubagent(root gjson.Result, inboundHeaders map[string]string) bool {
	if parentHdr := extractWSClaudeParentHeader(inboundHeaders); parentHdr != "" && !strings.HasPrefix(strings.ToLower(parentHdr), "conformance-client-") {
		return true
	}
	switch strings.ToLower(codexprim.LookupHeaderCI(inboundHeaders, "x-claude-code-request-class")) {
	case "subagent":
		return true
	case "main", "interactive", "background", "helper", "title":
		return false
	}
	sys := collectWSLeadingSystemLower(root)
	if sys == "" {
		return false
	}
	for _, sig := range wsClaudeSubagentSignatures {
		if strings.Contains(sys, sig) {
			return true
		}
	}
	return false
}

func collectWSLeadingSystemLower(root gjson.Result) string {
	var sb strings.Builder
	if inst := strings.TrimSpace(root.Get("instructions").Str); inst != "" {
		sb.WriteString(strings.ToLower(inst))
		sb.WriteByte('\n')
	}
	if in := root.Get("input"); in.IsArray() {
		for _, item := range in.Array() {
			role := item.Get("role").Str
			if role != "developer" && role != "system" {
				break
			}
			sb.WriteString(strings.ToLower(extractWSAnchorContentSample(item.Get("content"))))
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func shortSHA256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:16])
}
