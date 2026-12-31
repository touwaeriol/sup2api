package wiredisguise

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/jsonedit"
)

type rliteFunctionTool struct {
	Type         string          `json:"type"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	Strict       bool            `json:"strict"`
	DeferLoading bool            `json:"defer_loading,omitempty"`
	Parameters   json.RawMessage `json:"parameters"`
}

type rliteCustomTool struct {
	Type         string          `json:"type"`
	Name         string          `json:"name"`
	Description  string          `json:"description"`
	DeferLoading bool            `json:"defer_loading,omitempty"`
	Format       json.RawMessage `json:"format"`
}

type rliteToolSearchSpec struct {
	Type        string          `json:"type"`
	Execution   string          `json:"execution"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type rliteNamespace struct {
	Type        string            `json:"type"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Tools       []json.RawMessage `json:"tools"`
}

var (
	emptyObjectParams = json.RawMessage(`{"type":"object","properties":{}}`)
	defaultTextFormat = json.RawMessage(`{"type":"text","syntax":"","definition":""}`)
	defaultArrayItems = []byte(`{"type":"string"}`)

	allowedSchemaKeywords = map[string]bool{
		"type":                 true,
		"properties":           true,
		"required":             true,
		"additionalProperties": true,
		"items":                true,
		"minItems":             true,
		"enum":                 true,
		"description":          true,
		"anyOf":                true,
		"oneOf":                true,
		"allOf":                true,
		"$defs":                true,
		"definitions":          true,
		"$ref":                 true,
		"encrypted":            true,
	}

	schemaDictionaryKeywords = map[string]bool{
		"properties":  true,
		"$defs":       true,
		"definitions": true,
	}
	schemaArrayKeywords = map[string]bool{
		"anyOf": true,
		"oneOf": true,
		"allOf": true,
	}
)

func schemaDeclaresType(typ gjson.Result, target string) bool {
	if typ.Type == gjson.String {
		return typ.Str == target
	}
	if !typ.IsArray() {
		return false
	}
	found := false
	typ.ForEach(func(_, elem gjson.Result) bool {
		if elem.Type == gjson.String && elem.Str == target {
			found = true
			return false
		}
		return true
	})
	return found
}

func schemaHasExplicitType(typ gjson.Result) bool {
	switch {
	case !typ.Exists() || typ.Type == gjson.Null:
		return false
	case typ.Type == gjson.String:
		return strings.TrimSpace(typ.Str) != ""
	case typ.IsArray():
		return len(typ.Array()) > 0
	default:
		return true
	}
}

func schemaHasCompositionOrRef(v gjson.Result) bool {
	return v.Get("$ref").Exists() || v.Get("anyOf").Exists() || v.Get("oneOf").Exists() || v.Get("allOf").Exists()
}

func inferImplicitSchemaType(v gjson.Result) string {
	switch {
	case v.Get("properties").Exists() || v.Get("required").Exists() || v.Get("additionalProperties").Exists():
		return "object"
	case v.Get("items").Exists() || v.Get("prefixItems").Exists():
		return "array"
	case v.Get("const").Exists():
		c := v.Get("const")
		if c.Type == gjson.True || c.Type == gjson.False {
			return "boolean"
		}
		if c.Type == gjson.Number {
			return "number"
		}
		return "string"
	case v.Get("enum").Exists() || v.Get("format").Exists() || v.Get("pattern").Exists() ||
		v.Get("minLength").Exists() || v.Get("maxLength").Exists():
		return "string"
	case v.Get("minimum").Exists() || v.Get("maximum").Exists() || v.Get("exclusiveMinimum").Exists() ||
		v.Get("exclusiveMaximum").Exists() || v.Get("multipleOf").Exists():
		return "number"
	default:
		return ""
	}
}

func sanitizeSchemaNode(d *jsonedit.Doc, v gjson.Result, forceObjectIfEmpty bool) {
	if v.Type == gjson.True || v.Type == gjson.False {
		d.Replace(v, defaultArrayItems)
		return
	}
	if !v.IsObject() {
		return
	}
	obj := d.Object(v)
	if constVal := v.Get("const"); constVal.Exists() {
		obj.Delete("const")
		obj.Set("enum", compactOrRawJSON([]byte("["+constVal.Raw+"]")))
	}

	typ := v.Get("type")
	isObject := schemaDeclaresType(typ, "object")
	isArray := schemaDeclaresType(typ, "array")
	if !schemaHasExplicitType(typ) && !schemaHasCompositionOrRef(v) {
		inferred := inferImplicitSchemaType(v)
		if inferred == "" && forceObjectIfEmpty {
			inferred = "object"
		}
		if inferred == "" {
			retainOnlyEncryptedTrue(obj, v)
			return
		}
		obj.Set("type", []byte(strconv.Quote(inferred)))
		isObject = inferred == "object"
		isArray = inferred == "array"
	}
	if isObject && !v.Get("properties").Exists() {
		obj.Set("properties", []byte("{}"))
	}
	if isArray && !v.Get("items").Exists() {
		obj.Set("items", defaultArrayItems)
	}
	sanitizeSchemaChildrenAndFilterKeys(d, obj, v)
}

func retainOnlyEncryptedTrue(obj jsonedit.Object, v gjson.Result) {
	v.ForEach(func(k, child gjson.Result) bool {
		if k.Str != "encrypted" || child.Type != gjson.True {
			obj.Delete(k.Str)
		}
		return true
	})
}

func sanitizeSchemaChildrenAndFilterKeys(d *jsonedit.Doc, obj jsonedit.Object, v gjson.Result) {
	v.ForEach(func(k, child gjson.Result) bool {
		sanitizeSchemaChild(d, obj, k.Str, child)
		return true
	})
}

func sanitizeSchemaChild(d *jsonedit.Doc, obj jsonedit.Object, key string, child gjson.Result) {
	if key == "const" {
		return
	}
	if !allowedSchemaKeywords[key] || (key == "encrypted" && child.Type != gjson.True) {
		obj.Delete(key)
		return
	}
	switch {
	case schemaDictionaryKeywords[key]:
		sanitizeSchemaDictField(d, obj, key, child)
	case key == "items":
		sanitizeSchemaItemsField(d, obj, child)
	case schemaArrayKeywords[key]:
		sanitizeSchemaCompositionArray(d, child)
	case key == "additionalProperties":
		sanitizeSchemaAdditionalProps(d, obj, child)
	}
}

func sanitizeSchemaDictField(d *jsonedit.Doc, obj jsonedit.Object, key string, child gjson.Result) {
	if !child.IsObject() {
		if key != "properties" {
			obj.Delete(key)
		}
		return
	}
	child.ForEach(func(_, subSchema gjson.Result) bool {
		sanitizeSchemaNode(d, subSchema, false)
		return true
	})
}

func sanitizeSchemaItemsField(d *jsonedit.Doc, obj jsonedit.Object, child gjson.Result) {
	switch {
	case child.IsObject() || child.Type == gjson.True || child.Type == gjson.False:
		sanitizeSchemaNode(d, child, false)
	case child.IsArray():
		d.Replace(child, foldTupleItemsArray(child))
	default:
		obj.Delete("items")
	}
}

func foldTupleItemsArray(arr gjson.Result) []byte {
	elems := arr.Array()
	if len(elems) == 0 {
		return []byte("{}")
	}
	sanitized := make([]json.RawMessage, 0, len(elems))
	for _, elem := range elems {
		switch {
		case elem.IsObject():
			sanitized = append(sanitized, sanitizeSchemaBytesWithMode([]byte(elem.Raw), false))
		case elem.Type == gjson.True || elem.Type == gjson.False:
			sanitized = append(sanitized, defaultArrayItems)
		default:
			sanitized = append(sanitized, []byte("{}"))
		}
	}
	return marshalJSONNoEscape(struct {
		AnyOf []json.RawMessage `json:"anyOf"`
	}{AnyOf: sanitized})
}

func sanitizeSchemaCompositionArray(d *jsonedit.Doc, child gjson.Result) {
	if !child.IsArray() {
		return
	}
	jsonedit.EachElement(child, func(elem gjson.Result) {
		sanitizeSchemaNode(d, elem, false)
	})
}

func sanitizeSchemaAdditionalProps(d *jsonedit.Doc, obj jsonedit.Object, child gjson.Result) {
	if child.IsObject() {
		sanitizeSchemaNode(d, child, false)
		return
	}
	if child.Type != gjson.True && child.Type != gjson.False {
		obj.Delete("additionalProperties")
	}
}

func sanitizeJSONSchemaBytes(raw []byte) json.RawMessage {
	return sanitizeSchemaBytesWithMode(raw, false)
}

func sanitizeSchemaBytesWithMode(raw []byte, forceRootObject bool) json.RawMessage {
	if trimmed := bytes.TrimSpace(raw); bytes.Equal(trimmed, []byte("true")) || bytes.Equal(trimmed, []byte("false")) {
		return defaultArrayItems
	}
	edited, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
		sanitizeSchemaNode(d, d.Root(), forceRootObject)
	})
	if err != nil {
		return compactOrRawJSON(raw)
	}
	return compactOrRawJSON(pruneUnreachableSchemaDefinitions(edited))
}

func sanitizeToolParameters(p gjson.Result) json.RawMessage {
	if !p.IsObject() {
		return emptyObjectParams
	}
	return sanitizeSchemaBytesWithMode([]byte(p.Raw), true)
}

func normalizeCustomToolFormat(f gjson.Result) json.RawMessage {
	if !f.IsObject() {
		return defaultTextFormat
	}
	raw := []byte(f.Raw)
	missingSyntax := !f.Get("syntax").Exists()
	missingDef := !f.Get("definition").Exists()
	if !missingSyntax && !missingDef {
		return compactOrRawJSON(raw)
	}
	edited, err := jsonedit.Edit(raw, func(d *jsonedit.Doc) {
		if missingSyntax {
			d.Set("syntax", []byte(`""`))
		}
		if missingDef {
			d.Set("definition", []byte(`""`))
		}
	})
	if err != nil {
		return compactOrRawJSON(raw)
	}
	return compactOrRawJSON(edited)
}

func normalizeToolSearchSpec(t gjson.Result) (json.RawMessage, bool) {
	if !isValidToolSearchSpec(t) {
		return nil, false
	}
	return marshalJSONNoEscape(rliteToolSearchSpec{
		Type:        "tool_search",
		Execution:   strings.TrimSpace(t.Get("execution").Str),
		Description: t.Get("description").Str,
		Parameters:  sanitizeToolParameters(t.Get("parameters")),
	}), true
}

func compactOrRawJSON(raw []byte) []byte {
	var buf bytes.Buffer
	if len(raw) > 0 && json.Compact(&buf, raw) == nil {
		return buf.Bytes()
	}
	return raw
}
