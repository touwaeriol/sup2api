package wiredisguise

import (
	"encoding/json"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

// rliteAdditionalToolsItem matches codex-rs ResponseItem::AdditionalTools
// (#[serde(tag = "type")]), serializing "type" BEFORE "id" ([P2] F-6).
type rliteAdditionalToolsItem struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
	Role  string          `json:"role"`
	Tools json.RawMessage `json:"tools"`
}

func normalizeRLiteMemberTool(t gjson.Result) (json.RawMessage, bool) {
	deferLoading := t.Get("defer_loading").Type == gjson.True
	switch t.Get("type").Str {
	case "function":
		name := extractToolSpecName(t)
		if name == "" {
			return nil, false
		}
		fn := t
		if strings.TrimSpace(t.Get("name").Str) == "" && t.Get("function").IsObject() {
			fn = t.Get("function")
		}
		if !deferLoading && fn.Get("defer_loading").Type == gjson.True {
			deferLoading = true
		}
		return marshalJSONNoEscape(rliteFunctionTool{
			Type:         "function",
			Name:         name,
			Description:  fn.Get("description").Str,
			Strict:       false,
			DeferLoading: deferLoading,
			Parameters:   sanitizeToolParameters(fn.Get("parameters")),
		}), true
	case "custom":
		name := strings.TrimSpace(t.Get("name").Str)
		if name == "" {
			return nil, false
		}
		return marshalJSONNoEscape(rliteCustomTool{
			Type:         "custom",
			Name:         name,
			Description:  t.Get("description").Str,
			DeferLoading: deferLoading,
			Format:       normalizeCustomToolFormat(t.Get("format")),
		}), true
	default:
		return nil, false
	}
}

// normalizeResponsesAPITools normalizes top-level tools[] and additional_tools.tools[] entries.
func normalizeResponsesAPITools(src []byte, tools gjson.Result, responsesLite bool) ([]byte, bool) {
	if !tools.IsArray() {
		return nil, false
	}
	arr := tools.Array()
	if len(arr) == 0 {
		return []byte("[]"), true
	}
	out := make([]json.RawMessage, 0, len(arr))
	for _, t := range arr {
		if !t.IsObject() {
			out = append(out, sliceOfResult(src, t))
			continue
		}
		typ := strings.TrimSpace(t.Get("type").Str)
		lowerTyp := strings.ToLower(typ)
		switch {
		case typ == "function" || typ == "custom":
			if norm, ok := normalizeRLiteMemberTool(t); ok {
				out = append(out, norm)
			} else {
				out = append(out, sliceOfResult(src, t))
			}
		case typ == "tool_search":
			if norm, ok := normalizeToolSearchSpec(t); ok {
				out = append(out, norm)
			} else {
				out = append(out, sliceOfResult(src, t))
			}
		case typ == "namespace":
			if norm, ok := normalizeNamespaceTool(t); ok {
				out = append(out, norm)
			}
		case isHostedWebSearchToolType(lowerTyp):
			if responsesLite {
				continue
			}
			out = append(out, normalizeHostedWebSearchTool(src, t))
		default:
			out = append(out, sanitizeGenericToolSchemas(src, t))
		}
	}
	return marshalJSONNoEscape(out), true
}

func normalizeHostedWebSearchTool(src []byte, t gjson.Result) json.RawMessage {
	rawTool := sliceOfResult(src, t)
	edited, err := jsonedit.Edit(rawTool, func(sub *jsonedit.Doc) {
		sub.Set("type", []byte(`"web_search"`))
	})
	if err != nil {
		return rawTool
	}
	return compactOrRawJSON(edited)
}

func normalizeNamespaceTool(t gjson.Result) (json.RawMessage, bool) {
	nsName := strings.TrimSpace(t.Get("name").Str)
	if nsName == "" || !t.Get("tools").IsArray() {
		return nil, false
	}
	rawArr := t.Get("tools").Array()
	subOut := make([]json.RawMessage, 0, len(rawArr))
	for _, sub := range rawArr {
		if norm, ok := normalizeRLiteMemberTool(sub); ok {
			subOut = append(subOut, norm)
		}
	}
	if len(subOut) == 0 && len(rawArr) > 0 {
		return nil, false
	}
	return marshalJSONNoEscape(rliteNamespace{
		Type:        "namespace",
		Name:        nsName,
		Description: t.Get("description").Str,
		Tools:       subOut,
	}), true
}

func sanitizeGenericToolSchemas(src []byte, t gjson.Result) json.RawMessage {
	rawTool := sliceOfResult(src, t)
	if !t.Get("parameters").IsObject() && !t.Get("input_schema").IsObject() {
		return rawTool
	}
	edited, err := jsonedit.Edit(rawTool, func(sub *jsonedit.Doc) {
		if p := sub.Root().Get("parameters"); p.IsObject() {
			sub.Replace(p, sanitizeJSONSchemaBytes([]byte(p.Raw)))
		}
		if p := sub.Root().Get("input_schema"); p.IsObject() {
			sub.Replace(p, sanitizeJSONSchemaBytes([]byte(p.Raw)))
		}
	})
	if err != nil {
		return rawTool
	}
	return compactOrRawJSON(edited)
}

func appendRLiteMemberTools(tools gjson.Result, dst []json.RawMessage, strict bool) ([]json.RawMessage, bool) {
	if !tools.IsArray() {
		return dst, !strict
	}
	for _, sub := range tools.Array() {
		norm, valid := normalizeRLiteMemberTool(sub)
		if !valid {
			if strict {
				return nil, false
			}
			continue
		}
		dst = append(dst, norm)
	}
	return dst, true
}

type rliteNamespacePacker struct {
	members       []json.RawMessage
	fnDescription string
	fnInsertIdx   int
	outSpecs      []json.RawMessage
}

func (p *rliteNamespacePacker) addFunctionsMember(norm json.RawMessage) {
	if p.fnInsertIdx < 0 {
		p.fnInsertIdx = len(p.outSpecs)
	}
	p.members = append(p.members, norm)
}

func (p *rliteNamespacePacker) addNamespace(t gjson.Result, strict bool) bool {
	if strings.TrimSpace(t.Get("name").Str) != "functions" {
		if normNS, valid := normalizeNamespaceTool(t); valid {
			p.outSpecs = append(p.outSpecs, normNS)
		}
		return true
	}
	if desc := strings.TrimSpace(t.Get("description").Str); desc != "" {
		p.fnDescription = desc
	}
	prevLen := len(p.members)
	var ok bool
	p.members, ok = appendRLiteMemberTools(t.Get("tools"), p.members, strict)
	if !ok {
		return false
	}
	if p.fnInsertIdx < 0 && len(p.members) > prevLen {
		p.fnInsertIdx = len(p.outSpecs)
	}
	return true
}

func (p *rliteNamespacePacker) finalize() []json.RawMessage {
	if p.fnInsertIdx >= 0 && len(p.members) > 0 {
		nsBytes := marshalJSONNoEscape(rliteNamespace{
			Type:        "namespace",
			Name:        "functions",
			Description: p.fnDescription,
			Tools:       p.members,
		})
		p.outSpecs = append(p.outSpecs, nil)
		copy(p.outSpecs[p.fnInsertIdx+1:], p.outSpecs[p.fnInsertIdx:])
		p.outSpecs[p.fnInsertIdx] = nsBytes
	}
	return p.outSpecs
}

// normalizeAdditionalToolsSpecs normalizes inbound additional_tools.tools[] entries,
// folding flat function/custom tools into the "functions" namespace and skipping invalid specs.
func normalizeAdditionalToolsSpecs(src []byte, tools gjson.Result, responsesLite bool) ([]byte, bool) {
	if !tools.IsArray() {
		return nil, false
	}
	arr := tools.Array()
	if len(arr) == 0 {
		return []byte("[]"), true
	}
	packer := rliteNamespacePacker{fnInsertIdx: -1, outSpecs: make([]json.RawMessage, 0, len(arr))}
	for _, t := range arr {
		if !t.IsObject() {
			continue
		}
		typ := strings.TrimSpace(t.Get("type").Str)
		lowerTyp := strings.ToLower(typ)
		switch {
		case typ == "function" || typ == "custom":
			if norm, ok := normalizeRLiteMemberTool(t); ok {
				packer.addFunctionsMember(norm)
			}
		case typ == "namespace":
			_ = packer.addNamespace(t, false)
		case typ == "tool_search":
			if normTS, ok := normalizeToolSearchSpec(t); ok {
				packer.outSpecs = append(packer.outSpecs, normTS)
			}
		case isHostedWebSearchToolType(lowerTyp):
			if !responsesLite {
				packer.outSpecs = append(packer.outSpecs, normalizeHostedWebSearchTool(src, t))
			}
		default:
			packer.outSpecs = append(packer.outSpecs, sanitizeGenericToolSchemas(src, t))
		}
	}
	out := packer.finalize()
	if out == nil {
		out = []json.RawMessage{}
	}
	return marshalJSONNoEscape(out), true
}

// buildRLiteAdditionalTools packs top-level tools into ResponseItem::AdditionalTools
// matching codex-rs/tools/src/tool_spec.rs:94-139 & core/src/tools/spec_plan.rs:963.
func buildRLiteAdditionalTools(tools gjson.Result, threadID string) ([]byte, bool) {
	if !tools.IsArray() {
		return nil, true
	}
	packer := rliteNamespacePacker{fnInsertIdx: -1}
	for _, t := range tools.Array() {
		typ := strings.TrimSpace(t.Get("type").Str)
		lowerTyp := strings.ToLower(typ)
		switch {
		case typ == "function" || typ == "custom":
			norm, valid := normalizeRLiteMemberTool(t)
			if !valid {
				return nil, false
			}
			packer.addFunctionsMember(norm)
		case typ == "namespace":
			if !packer.addNamespace(t, true) {
				return nil, false
			}
		case typ == "tool_search":
			normTS, valid := normalizeToolSearchSpec(t)
			if !valid {
				return nil, false
			}
			packer.outSpecs = append(packer.outSpecs, normTS)
		case isHostedWebSearchToolType(lowerTyp):
			continue
		default:
			return nil, false
		}
	}
	outSpecs := packer.finalize()
	if len(outSpecs) == 0 {
		return nil, true
	}
	toolsJSON := marshalJSONNoEscape(outSpecs)
	atID := "at_" + ThreadContentUUIDv5(threadID, toolsJSON)
	return marshalJSONNoEscape(rliteAdditionalToolsItem{
		Type:  "additional_tools",
		ID:    atID,
		Role:  "developer",
		Tools: toolsJSON,
	}), true
}
