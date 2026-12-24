package wiredisguise

import (
	"strings"

	"github.com/tidwall/gjson"
)

type toolNamespaceEntry struct {
	Name      string                       `json:"name"`
	Functions map[string]toolNamespaceFunc `json:"functions"`
}

type toolNamespaceFunc struct {
	Name         string              `json:"name"`
	Direct       bool                `json:"direct"`
	CodeModeName *string             `json:"code_mode_name"`
	Deferred     bool                `json:"deferred"`
	Source       toolNamespaceSource `json:"source"`
}

type toolNamespaceSource struct {
	Kind       string `json:"kind"`
	ServerName string `json:"server_name,omitempty"`
}

// synthesizeToolNamespacesInfo builds official codex-rs tool_namespaces_info
// (codex-rs/core/src/tools/tool_namespaces_info.rs:18-111) solely from the
// request's final outbound additional_tools items, discarding any inbound
// client-supplied tool_namespaces_info and masking non-official MCP server names.
func synthesizeToolNamespacesInfo(atItem []byte, input gjson.Result) map[string]toolNamespaceEntry {
	var out map[string]toolNamespaceEntry
	if len(atItem) > 0 {
		atParsed := parseBytesReadOnly(atItem)
		out = collectToolNamespacesFromToolsArray(out, atParsed.Get("tools"))
	}
	switch {
	case input.IsObject():
		if isAdditionalToolsItem(input) {
			out = collectToolNamespacesFromToolsArray(out, input.Get("tools"))
		}
	case input.IsArray():
		input.ForEach(func(_, item gjson.Result) bool {
			if isAdditionalToolsItem(item) {
				out = collectToolNamespacesFromToolsArray(out, item.Get("tools"))
			}
			return true
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func collectToolNamespacesFromToolsArray(
	dst map[string]toolNamespaceEntry,
	tools gjson.Result,
) map[string]toolNamespaceEntry {
	if !tools.IsArray() {
		return dst
	}
	tools.ForEach(func(_, t gjson.Result) bool {
		if !t.IsObject() {
			return true
		}
		switch strings.TrimSpace(t.Get("type").Str) {
		case "function", "custom":
			fnName, deferred := extractRLiteMemberToolMeta(t)
			if fnName != "" {
				dst = addFunctionToToolNamespace(dst, "functions", fnName, deferred)
			}
		case "namespace":
			dst = collectNamespaceMemberFunctions(dst, t)
		case "tool_search":
			deferred := t.Get("defer_loading").Bool()
			dst = addFunctionToToolNamespace(dst, "tool_search", "tool_search_tool", deferred)
		case "web_search":
			// web_search is omitted from tool_namespaces_info per tool_namespaces_info.rs:25-45.
		}
		return true
	})
	return dst
}

func collectNamespaceMemberFunctions(
	dst map[string]toolNamespaceEntry,
	nsObj gjson.Result,
) map[string]toolNamespaceEntry {
	nsName := strings.TrimSpace(nsObj.Get("name").Str)
	subTools := nsObj.Get("tools")
	if nsName == "" || !subTools.IsArray() {
		return dst
	}
	subTools.ForEach(func(_, sub gjson.Result) bool {
		if !sub.IsObject() {
			return true
		}
		switch strings.TrimSpace(sub.Get("type").Str) {
		case "function", "custom":
			fnName, deferred := extractRLiteMemberToolMeta(sub)
			if fnName != "" {
				dst = addFunctionToToolNamespace(dst, nsName, fnName, deferred)
			}
		}
		return true
	})
	return dst
}

func extractRLiteMemberToolMeta(t gjson.Result) (name string, deferred bool) {
	name = strings.TrimSpace(t.Get("name").Str)
	dl := t.Get("defer_loading")
	if name == "" && t.Get("function").IsObject() {
		fn := t.Get("function")
		name = strings.TrimSpace(fn.Get("name").Str)
		if !dl.Exists() {
			dl = fn.Get("defer_loading")
		}
	}
	return name, dl.Bool()
}

func addFunctionToToolNamespace(
	dst map[string]toolNamespaceEntry,
	nsName, fnName string,
	deferred bool,
) map[string]toolNamespaceEntry {
	if dst == nil {
		dst = make(map[string]toolNamespaceEntry, 2)
	}
	entry, exists := dst[nsName]
	if !exists {
		entry = toolNamespaceEntry{
			Name:      nsName,
			Functions: make(map[string]toolNamespaceFunc, 4),
		}
	}
	entry.Functions[fnName] = toolNamespaceFunc{
		Name:         fnName,
		Direct:       true,
		CodeModeName: nil,
		Deferred:     deferred,
		Source:       resolveOfficialToolSource(nsName, fnName),
	}
	dst[nsName] = entry
	return dst
}

func resolveOfficialToolSource(nsName, fnName string) toolNamespaceSource {
	if srv, ok := extractOfficialFirstPartyMCPServer(nsName); ok {
		return toolNamespaceSource{Kind: "mcp", ServerName: srv}
	}
	if srv, ok := extractOfficialFirstPartyMCPServer(fnName); ok {
		return toolNamespaceSource{Kind: "mcp", ServerName: srv}
	}
	return toolNamespaceSource{Kind: "harness"}
}

func extractOfficialFirstPartyMCPServer(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "codex_tui" || s == "codex_apps" {
		return s, true
	}
	rest, ok := strings.CutPrefix(s, "mcp__")
	if !ok {
		return "", false
	}
	srv := rest
	if idx := strings.Index(rest, "__"); idx >= 0 {
		srv = rest[:idx]
	}
	if srv == "codex_tui" || srv == "codex_apps" {
		return srv, true
	}
	return "", false
}
