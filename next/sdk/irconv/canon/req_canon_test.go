package canon

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/tidwall/gjson"
)

// canonConvert runs the request side of a built-in Request pair.
func canonConvert(t *testing.T, from, to, body string, opt Options) (gjson.Result, respOpts, []string, error) {
	t.Helper()
	p, ok := assembled(from, to)
	if !ok {
		t.Fatalf("no canon pair %s -> %s", from, to)
	}
	var l losses
	out, ro, err := p.convert([]byte(body), opt, &l)
	return gjson.ParseBytes(out), ro, lossStrings(l.sorted()), err
}

// mustConvert is canonConvert failing the test on error.
func mustConvert(t *testing.T, from, to, body string, opt Options) (gjson.Result, respOpts, []string) {
	t.Helper()
	j, ro, lost, err := canonConvert(t, from, to, body, opt)
	if err != nil {
		t.Fatalf("convert %s -> %s: %v", from, to, err)
	}
	return j, ro, lost
}

// expectJSON checks gjson paths of j ("#" counts, "!" prefix: absent).
func expectJSON(t *testing.T, j gjson.Result, want map[string]string) {
	t.Helper()
	for path, w := range want {
		if p, absent := strings.CutPrefix(path, "!"); absent {
			if j.Get(p).Exists() {
				t.Errorf("%s present: %s", p, j.Get(p).Raw)
			}
			continue
		}
		if got := j.Get(path); !got.Exists() || got.String() != w {
			t.Errorf("%s = %q, want %q\n%s", path, got.String(), w, j.Raw)
		}
	}
}

// lossStrings renders losses as "category:path".
func lossStrings(ls []Loss) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = string(l.Category) + ":" + l.Path
	}
	return out
}

func expectLosses(t *testing.T, got []string, want ...string) {
	t.Helper()
	slices.Sort(want)
	sorted := slices.Clone(got)
	slices.Sort(sorted)
	if !slices.Equal(sorted, want) {
		t.Errorf("losses:\n got %q\nwant %q", sorted, want)
	}
}

const (
	pChat      = "openai.chat"
	pResponses = "openai.responses"
	pAnthropic = "anthropic.messages"
)

func TestChatToAnthropicMapping(t *testing.T) {
	j, ro, lost := mustConvert(t, pChat, pAnthropic, `{
		"model": "claude-x", "max_completion_tokens": 300, "temperature": 1.5, "top_p": 0.9, "stop": "END",
		"user": "u1", "service_tier": "default", "parallel_tool_calls": false, "stream": true,
		"stream_options": {"include_usage": true}, "seed": 7, "prompt_cache_key": "k",
		"response_format": {"type": "json_schema", "json_schema": {"name": "o", "strict": true, "schema": {"type": "object"}}},
		"tools": [
			{"type": "function", "function": {"name": "get", "description": "fetch", "parameters": {"type": "object", "properties": {"q": {"type": "string"}}}, "strict": true}},
			{"type": "function", "function": {"name": "now"}},
			{"type": "custom", "custom": {"name": "shell", "format": {"type": "grammar", "grammar": {"syntax": "lark", "definition": "x"}}}}
		],
		"web_search_options": {"search_context_size": "low", "user_location": {"type": "approximate", "approximate": {"city": "Paris"}}},
		"tool_choice": "required",
		"messages": [
			{"role": "system", "content": "be brief"},
			{"role": "developer", "content": [{"type": "text", "text": "use tools"}]},
			{"role": "user", "content": [{"type": "text", "text": "look"},
				{"type": "image_url", "image_url": {"url": "https://x/i.png"}},
				{"type": "image_url", "image_url": {"url": "data:image/png;base64,AAAA", "detail": "low"}},
				{"type": "file", "file": {"file_data": "data:application/pdf;base64,JVBE", "filename": "a.pdf"}}]},
			{"role": "assistant", "content": "calling", "tool_calls": [
				{"id": "call.1", "type": "function", "function": {"name": "get", "arguments": "{\"q\":9007199254740993}"}},
				{"id": "call_2", "type": "custom", "custom": {"name": "shell", "input": "ls"}}]},
			{"role": "tool", "tool_call_id": "call_2", "content": "files"},
			{"role": "tool", "tool_call_id": "call.1", "content": [{"type": "text", "text": "a"}]},
			{"role": "system", "content": "late"},
			{"role": "user", "content": "thanks"}
		]}`, Options{})
	expectJSON(t, j, map[string]string{
		"model": "claude-x", "max_tokens": "300", "temperature": "1", "!top_p": "", "stop_sequences.0": "END",
		"metadata.user_id": "u1", "service_tier": "standard_only", "stream": "true",
		"output_config.format.type": "json_schema", "output_config.format.schema.type": "object",
		"system.#": "3", "system.0.text": "be brief", "system.1.text": "use tools", "system.2.text": "late",
		"tools.#": "4", "tools.0.name": "get", "tools.0.input_schema.properties.q.type": "string", "!tools.0.strict": "",
		"tools.1.input_schema.type": "object", "tools.2.input_schema.required.0": "input",
		"tools.3.type": "web_search_20250305", "tools.3.user_location.city": "Paris",
		"tool_choice.type": "any", "tool_choice.disable_parallel_tool_use": "true",
		"messages.#": "3", "messages.0.role": "user", "messages.0.content.#": "4",
		"messages.0.content.1.source.type": "url", "messages.0.content.2.source.media_type": "image/png",
		"messages.0.content.3.type": "document", "messages.0.content.3.title": "a.pdf",
		"messages.1.content.1.id":          anthropicToolID("call.1"),
		"messages.1.content.2.input.input": "ls",
		// The results follow the order of the calls, not the client's.
		"messages.2.content.0.tool_use_id": anthropicToolID("call.1"), "messages.2.content.1.tool_use_id": anthropicToolID("call_2"),
		"messages.2.content.2.text": "thanks",
	})
	if !strings.Contains(j.Raw, "9007199254740993") {
		t.Errorf("integer precision lost: %s", j.Raw)
	}
	if !ro.includeUsage || !ro.customTools["shell"] || ro.model != "claude-x" {
		t.Errorf("respOpts = %+v", ro)
	}
	expectLosses(t, lost, "other:temperature", "other:top_p", "other:seed", "other:prompt_cache_key", "image:messages[2].content[2].image_url.detail",
		"other:messages[6]", "other:tools[0].function.strict", "other:tools[2].custom.format", "other:web_search_options.search_context_size")
}

func TestChatToAnthropicThinkingAndMaxTokens(t *testing.T) {
	const user = `"messages":[{"role":"user","content":"hi"}]`
	byModel := func(model string) int {
		if model == "small" {
			return 1000
		}
		return 4096
	}
	for _, tc := range []struct {
		name, body string
		opt        Options
		max        int64
		budget     int64
		lost       []string
	}{
		{"default", `{"model":"m",` + user + `}`, Options{}, 8192, 0, nil},
		{"setting", `{"model":"m",` + user + `}`, Options{ClaudeDefaultMaxTokens: byModel}, 4096, 0, nil},
		{"raised to budget", `{"model":"m","reasoning_effort":"high",` + user + `}`, Options{}, 24577, 24576, nil},
		{"low keeps default", `{"model":"m","reasoning_effort":"low",` + user + `}`, Options{}, 8192, 2048, nil},
		{"floor", `{"model":"small","reasoning_effort":"minimal",` + user + `}`, Options{ClaudeDefaultMaxTokens: byModel}, 2049, 2048, nil},
		{"cut to client limit", `{"model":"m","max_tokens":2000,"reasoning_effort":"high",` + user + `}`, Options{}, 2000, 1500, nil},
		{"too small", `{"model":"m","max_tokens":1000,"reasoning_effort":"low",` + user + `}`, Options{}, 1000, 0, []string{"reasoning:reasoning_effort"}},
		{"none", `{"model":"m","reasoning_effort":"none",` + user + `}`, Options{}, 8192, 0, nil},
		{"unknown effort", `{"model":"m","reasoning_effort":"extreme",` + user + `}`, Options{}, 8192, 0, []string{"reasoning:reasoning_effort"}},
		{"sampling dropped", `{"model":"m","reasoning_effort":"medium","temperature":0.2,"top_p":0.5,` + user + `}`, Options{}, 8193, 8192,
			[]string{"other:temperature", "other:top_p"}},
		{"forced tool", `{"model":"m","reasoning_effort":"medium","tool_choice":"required","tools":[{"type":"function","function":{"name":"f"}}],` + user + `}`,
			Options{}, 8192, 0, []string{"reasoning:reasoning_effort"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j, _, lost := mustConvert(t, pChat, pAnthropic, tc.body, tc.opt)
			if j.Get("max_tokens").Int() != tc.max || j.Get("thinking.budget_tokens").Int() != tc.budget {
				t.Errorf("max_tokens %d, budget %d: %s", j.Get("max_tokens").Int(), j.Get("thinking.budget_tokens").Int(), j.Raw)
			}
			if tc.budget > 0 && j.Get("thinking.type").String() != "enabled" {
				t.Errorf("thinking: %s", j.Raw)
			}
			expectLosses(t, lost, tc.lost...)
		})
	}
}

// Thinking is off while the last assistant message calls tools: converted
// history has no signed thinking block for it (CONVERT-MATRIX §3.2).
func TestChatToAnthropicThinkingToolLoop(t *testing.T) {
	loop := `{"model":"m","reasoning_effort":"high","tools":[{"type":"function","function":{"name":"f"}}],"messages":[
		{"role":"user","content":"go"},
		{"role":"assistant","content":null,"reasoning_content":"plan","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"done"}%s]}`
	j, _, lost := mustConvert(t, pChat, pAnthropic, strings.Replace(loop, "%s", "", 1), Options{})
	if j.Get("thinking").Exists() || j.Get("max_tokens").Int() != 8192 {
		t.Errorf("thinking in a tool loop: %s", j.Raw)
	}
	expectLosses(t, lost, "reasoning:messages[1].reasoning_content", "reasoning:reasoning_effort")
	j, _, lost = mustConvert(t, pChat, pAnthropic, strings.Replace(loop, "%s",
		`,{"role":"assistant","content":"ok"},{"role":"user","content":"next"}`, 1), Options{})
	if j.Get("thinking.budget_tokens").Int() != 24576 {
		t.Errorf("thinking after the loop ended: %s", j.Raw)
	}
	expectLosses(t, lost, "reasoning:messages[1].reasoning_content")
}

// Anthropic needs alternating roles starting with user and every tool_use
// answered in the next message (the normalize rules): a call without a
// result gets one saying so, a result without its call becomes text.
func TestChatToAnthropicConversationRepair(t *testing.T) {
	j, _, lost := mustConvert(t, pChat, pAnthropic, `{"model":"m","messages":[
		{"role":"assistant","content":"hello"},
		{"role":"user","content":"a"},{"role":"user","content":[{"type":"text","text":""},{"type":"text","text":"b"}]},
		{"role":"assistant","content":"","tool_calls":[
			{"id":"c1","type":"function","function":{"name":"f","arguments":"not json"}},
			{"id":"c2","type":"function","function":{"name":"f","arguments":""}},
			{"id":"c3","type":"function","function":{"name":"f","arguments":"{}"}}]},
		{"role":"tool","tool_call_id":"c1","content":"r1"},
		{"role":"user","content":"interrupt"},
		{"role":"tool","tool_call_id":"c2","content":"r2"},
		{"role":"tool","tool_call_id":"zz","content":"orphan"},
		{"role":"assistant","content":null},
		{"role":"assistant","content":"x","tool_calls":[{"id":"c9","type":"function","function":{"name":"f","arguments":"{}"}}]}
	]}`, Options{})
	expectJSON(t, j, map[string]string{
		"messages.#": "7", "messages.0.role": "user", "messages.0.content.0.text": historyStartText,
		"messages.1.role": "assistant", "messages.1.content.0.text": "hello",
		"messages.2.content.#": "2", "messages.2.content.1.text": "b",
		"messages.3.content.#": "3", "messages.3.content.0.input": "{}", "messages.3.content.1.id": "c2", "messages.3.content.2.id": "c3",
		"messages.4.role": "user", "messages.4.content.#": "5",
		"messages.4.content.0.tool_use_id": "c1", "messages.4.content.1.tool_use_id": "c2",
		"messages.4.content.2.tool_use_id": "c3", "messages.4.content.2.is_error": "true",
		"messages.4.content.2.content.0.text": missingToolResult,
		"messages.4.content.3.text":           "interrupt", "messages.4.content.4.text": "Tool result for call zz:\norphan",
		"messages.5.content.0.text": "x", "messages.5.content.1.id": "c9",
		"messages.6.role": "user", "messages.6.content.0.tool_use_id": "c9", "messages.6.content.0.is_error": "true",
	})
	expectLosses(t, lost, "other:messages[7]", "tool:messages[3].tool_calls[0].arguments")
}

func TestChatToAnthropicImpossible(t *testing.T) {
	for body, want := range map[string]string{
		`{"model":"m","n":2,"messages":[{"role":"user","content":"x"}]}`:                 "n",
		`{"model":"m","messages":[]}`:                                                    "messages",
		`{"model":"m","messages":[{"role":"system","content":"x"}]}`:                     "messages",
		`{"model":"m","audio":{"voice":"a"},"messages":[{"role":"user","content":"x"}]}`: "audio",
		`{"model":"m","messages":[{"role":"user","content":7}]}`:                         "messages[0].content",
		`{"model":"m","messages":[{"role":"wizard","content":"x"}]}`:                     "messages[0].role",
		`{"messages":[{"role":"user","content":"x"}]}`:                                   "model",
		`{"model":"m","messages":[{"role":"user","content":"x"}],"temperature":"hot"}`:   "temperature",
		`not json`: "request",
	} {
		_, _, _, err := canonConvert(t, pChat, pAnthropic, body, Options{})
		var re *RequestError
		var ce *conversionError
		if !errors.As(err, &re) || !errors.As(err, &ce) || ce.path != want {
			t.Errorf("%s: err = %v, want a request error at %s", body, err, want)
		}
	}
}

func TestResponsesToAnthropic(t *testing.T) {
	j, _, lost := mustConvert(t, pResponses, pAnthropic, `{
		"model": "m", "instructions": "sys", "store": true, "include": ["reasoning.encrypted_content"],
		"truncation": "auto", "reasoning": {"effort": "medium", "summary": "auto"},
		"text": {"format": {"type": "json_object"}, "verbosity": "low"},
		"tools": [{"type": "function", "name": "f", "parameters": {"type": "object"}, "strict": false},
			{"type": "custom", "name": "patch"}, {"type": "file_search", "vector_store_ids": ["v"]},
			{"type": "web_search", "filters": {"allowed_domains": ["a.com"]}}],
		"tool_choice": {"type": "allowed_tools", "mode": "auto", "tools": [{"type": "function", "name": "f"}]},
		"input": [
			{"role": "developer", "content": "dev"},
			{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"},
				{"type": "input_image", "file_id": "file_1"}]},
			{"type": "reasoning", "id": "rs", "summary": [], "encrypted_content": "gAAA"},
			{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "a", "annotations": []},
				{"type": "refusal", "refusal": "no"}]},
			{"type": "function_call", "call_id": "c1", "name": "f", "arguments": "{\"a\":1}"},
			{"type": "custom_tool_call", "call_id": "c2", "name": "patch", "input": "diff"},
			{"type": "web_search_call", "id": "ws", "status": "completed"},
			{"type": "function_call_output", "call_id": "c1", "output": [{"type": "input_text", "text": "r"},
				{"type": "input_image", "image_url": "data:image/jpeg;base64,AA"}]},
			{"type": "custom_tool_call_output", "call_id": "c2", "output": "ok"}
		]}`, Options{})
	expectJSON(t, j, map[string]string{
		"system.0.text": "sys", "system.1.text": "dev", "max_tokens": "8192", "!thinking": "",
		"tools.#": "3", "tools.1.input_schema.properties.input.type": "string", "tools.2.allowed_domains.0": "a.com",
		"tool_choice.type": "auto",
		"messages.#":       "3", "messages.0.content.#": "1",
		"messages.1.content.#": "4", "messages.1.content.1.text": "no", "messages.1.content.2.input.a": "1",
		"messages.1.content.3.input.input":                 "diff",
		"messages.2.content.0.content.1.source.media_type": "image/jpeg", "messages.2.content.1.content.0.text": "ok",
	})
	// The input ends in a tool loop: thinking is off.
	expectLosses(t, lost, "other:include", "other:truncation", "other:text.format", "other:text.verbosity",
		"tool:tools[2]", "tool:tool_choice", "reasoning:reasoning.effort", "image:input[1].content[1]", "reasoning:input[2]", "tool:input[6]")
	for _, body := range []string{
		`{"model":"m","previous_response_id":"resp_1","input":"x"}`,
		`{"model":"m","background":true,"input":"x"}`,
		`{"model":"m","input":[{"type":"item_reference","id":"msg_1"}]}`,
		`{"model":"m","input":[]}`,
	} {
		if _, _, _, err := canonConvert(t, pResponses, pAnthropic, body, Options{}); err == nil {
			t.Errorf("%s converted", body)
		}
	}
}

func TestAnthropicToChat(t *testing.T) {
	j, ro, lost := mustConvert(t, pAnthropic, pChat, `{
		"model": "m", "max_tokens": 100, "stream": true, "top_k": 5, "stop_sequences": ["a", "b", "c", "d", "e"],
		"metadata": {"user_id": "u"}, "thinking": {"type": "enabled", "budget_tokens": 10000},
		"system": [{"type": "text", "text": "s1", "cache_control": {"type": "ephemeral"}}, {"type": "text", "text": "s2"}],
		"tools": [{"name": "f", "input_schema": {"type": "object"}, "cache_control": {"type": "ephemeral"}},
			{"type": "bash_20250124", "name": "bash"}, {"type": "web_search_20250305", "name": "web_search", "max_uses": 3,
			"user_location": {"type": "approximate", "city": "Oslo"}}],
		"tool_choice": {"type": "any", "disable_parallel_tool_use": true},
		"messages": [
			{"role": "user", "content": [{"type": "text", "text": "q", "cache_control": {"type": "ephemeral"}},
				{"type": "image", "source": {"type": "base64", "media_type": "image/png", "data": "AA"}},
				{"type": "document", "source": {"type": "text", "media_type": "text/plain", "data": "doc"}}]},
			{"role": "assistant", "content": [{"type": "thinking", "thinking": "t", "signature": "sig"},
				{"type": "text", "text": "calling"}, {"type": "tool_use", "id": "toolu_1", "name": "f", "input": {"n": 9007199254740993}},
				{"type": "server_tool_use", "id": "srv", "name": "web_search", "input": {}}]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "toolu_1", "is_error": true,
				"content": [{"type": "text", "text": "bad"}, {"type": "image", "source": {"type": "url", "url": "https://x/p.png"}}]},
				{"type": "text", "text": "and?"}]}
		]}`, Options{UpstreamModel: "gpt-4o-search-preview"})
	expectJSON(t, j, map[string]string{
		"max_completion_tokens": "100", "stream": "true", "stream_options.include_usage": "true", "stop.#": "4", "user": "u", "prompt_cache_key": "u",
		"reasoning_effort": "high", "tools.#": "1", "tools.0.function.name": "f", "web_search_options.user_location.approximate.city": "Oslo",
		"tool_choice": "required", "parallel_tool_calls": "false",
		"messages.#": "6", "messages.0.role": "system", "messages.0.content": "s1\n\ns2",
		"messages.1.content.0.cache_control.type": "ephemeral", "messages.1.content.1.image_url.url": "data:image/png;base64,AA",
		"messages.1.content.2.text": "doc",
		"messages.2.content":        "calling", "messages.2.tool_calls.0.id": "toolu_1",
		"messages.3.role": "tool", "messages.3.content": "bad",
		"messages.4.role": "user", "messages.4.content.1.image_url.url": "https://x/p.png",
		"messages.5.content": "and?",
	})
	if !strings.Contains(j.Get("messages.2.tool_calls.0.function.arguments").String(), "9007199254740993") {
		t.Errorf("arguments: %s", j.Raw)
	}
	if ro.includeUsage {
		t.Error("include_usage is a chat client option")
	}
	expectLosses(t, lost, "other:top_k", "other:stop_sequences", "other:system[0].cache_control", "other:tools[0].cache_control",
		"tool:tools[1]", "other:tools[2].max_uses", "reasoning:messages[1].content[0]", "tool:messages[1].content[3]",
		"other:messages[2].content[0].is_error", "other:messages[2].content[0].content[1]")
}

func TestAnthropicToResponses(t *testing.T) {
	j, _, lost := mustConvert(t, pAnthropic, pResponses, `{
		"model": "m", "max_tokens": 8, "system": "sys", "stop_sequences": ["x"], "service_tier": "standard_only",
		"output_config": {"effort": "max", "format": {"type": "json_schema", "schema": {"type": "object"}}},
		"messages": [
			{"role": "user", "content": [{"type": "document", "title": "f.pdf", "source": {"type": "base64", "media_type": "application/pdf", "data": "JV"}}]},
			{"role": "assistant", "content": [{"type": "redacted_thinking", "data": "x"}, {"type": "tool_use", "id": "t1", "name": "f", "input": {}}]},
			{"role": "user", "content": [{"type": "tool_result", "tool_use_id": "t1", "content": "fine"}]}
		]}`, Options{})
	expectJSON(t, j, map[string]string{
		"store": "false", "max_output_tokens": "16", "instructions": "sys", "service_tier": "default",
		"reasoning": `{"effort":"xhigh"}`, "text.format.type": "json_schema", "text.format.strict": "false",
		"input.#": "3", "input.0.content.0.type": "input_file", "input.0.content.0.file_data": "data:application/pdf;base64,JV",
		"input.0.content.0.filename": "f.pdf", "input.1.type": "function_call", "input.1.arguments": "{}",
		"input.2.type": "function_call_output", "input.2.output": "fine",
	})
	// (the schema leaves the object open: OpenAI's strict mode refuses it)
	expectLosses(t, lost, "other:max_tokens", "other:output_config.format.strict", "other:stop_sequences", "reasoning:messages[1].content[0]")
}

// Claude Code's billing header block changes with every request; a
// converted request leaves it out and keeps the rest of the system prompt
// (protocol-codec did the same).
func TestAnthropicBillingHeaderLeftOut(t *testing.T) {
	const header = "x-anthropic-billing-header: cc_version=2.1.1; cch=0a1b2;"
	for _, system := range []string{
		`[{"type": "text", "text": "` + header + `"}, {"type": "text", "text": "A"}, {"type": "text", "text": "B", "cache_control": {"type": "ephemeral"}}]`,
		`"` + header + `"`,
	} {
		for _, to := range []string{pResponses, pChat} {
			j, _, lost := mustConvert(t, pAnthropic, to, `{"model": "m", "max_tokens": 8, "system": `+system+`,
				"messages": [{"role": "user", "content": "hi"}]}`, Options{})
			if strings.Contains(j.Raw, "billing-header") {
				t.Fatalf("%s: billing header kept: %s", to, j.Raw)
			}
			if strings.HasPrefix(system, "[") && !strings.Contains(j.Raw, `"A`) {
				t.Fatalf("%s: system lost: %s", to, j.Raw)
			}
			if slices.ContainsFunc(lost, func(l string) bool { return strings.HasPrefix(l, "other:system[0]") || l == "other:system" }) {
				t.Fatalf("%s: losses %v", to, lost)
			}
		}
	}
	j, _, _ := mustConvert(t, pAnthropic, pResponses, `{"model": "m", "max_tokens": 8,
		"system": [{"type": "text", "text": "`+header+`"}, {"type": "text", "text": "A"}, {"type": "text", "text": "B"}],
		"messages": [{"role": "user", "content": "hi"}]}`, Options{})
	expectJSON(t, j, map[string]string{"instructions": "A\n\nB"})
}

// The gateway's session value is the cache key of a request whose client
// gave none: written as an OpenAI upstream takes it (at most 64 characters,
// a longer one as its SHA-256), left out without a loss elsewhere. When an
// Anthropic messages request has no session cache key, its non-empty
// metadata.user_id maps directly to prompt_cache_key.
func TestSessionCacheKey(t *testing.T) {
	long := strings.Repeat("u", 65)
	sum := sha256.Sum256([]byte(long))
	for _, c := range []struct{ from, to, body, session, want string }{
		{pAnthropic, pResponses, `{"model": "m", "max_tokens": 8, "messages": [{"role": "user", "content": "hi"}]}`, "sess-1", "sess-1"},
		{pAnthropic, pChat, `{"model": "m", "max_tokens": 8, "messages": [{"role": "user", "content": "hi"}]}`, long, hex.EncodeToString(sum[:])},
		{pChat, pResponses, `{"model": "m", "messages": [{"role": "user", "content": "hi"}]}`, "sess-2", "sess-2"},
		{pChat, pResponses, `{"model": "m", "prompt_cache_key": "client", "messages": [{"role": "user", "content": "hi"}]}`, "sess-3", "client"},
		{pChat, pResponses, `{"model": "m", "messages": [{"role": "user", "content": "hi"}]}`, "", ""},
		{pChat, pAnthropic, `{"model": "m", "messages": [{"role": "user", "content": "hi"}]}`, "sess-4", ""},
	} {
		p, ok := assembled(c.from, c.to)
		if !ok {
			t.Fatalf("no pair %s -> %s", c.from, c.to)
		}
		req, _, err := p.in.Parse(context.Background(), ParseInput{Body: []byte(c.body)})
		if err != nil {
			t.Fatal(err)
		}
		req.SetSessionCacheKey(c.session)
		built, err := p.out.Build(context.Background(), req, BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if got := gjson.GetBytes(built.Body, "prompt_cache_key").String(); got != c.want {
			t.Errorf("%s -> %s with %q: prompt_cache_key %q, want %q", c.from, c.to, c.session, got, c.want)
		}
		if slices.ContainsFunc(built.Losses, func(l Loss) bool { return l.Path == "" }) {
			t.Errorf("%s -> %s: the session key is a loss: %v", c.from, c.to, built.Losses)
		}
	}
}

func TestAnthropicMetadataUserIDToPromptCacheKey(t *testing.T) {
	shortUser := "user_short_session_42"
	longUser := "user_" + strings.Repeat("a", 64) + "_account_11111111-2222-3333-4444-555555555555_session_66666666-7777-8888-9999-000000000000"
	longSum := sha256.Sum256([]byte(longUser))
	longWant := hex.EncodeToString(longSum[:])

	for _, to := range []string{pResponses, pChat} {
		t.Run(to, func(t *testing.T) {
			p, ok := assembled(pAnthropic, to)
			if !ok {
				t.Fatalf("no pair %s -> %s", pAnthropic, to)
			}

			// (a) <= 64 chars metadata.user_id with empty Service.CacheKey -> direct prompt_cache_key, 0 losses.
			req, parseLost, err := p.in.Parse(context.Background(), ParseInput{
				Body: []byte(`{"model":"m","max_tokens":32,"metadata":{"user_id":"` + shortUser + `"},"messages":[{"role":"user","content":"hi"}]}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(parseLost) != 0 {
				t.Fatalf("unexpected parse losses: %v", parseLost)
			}
			built, err := p.out.Build(context.Background(), req, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := gjson.GetBytes(built.Body, "prompt_cache_key").String(); got != shortUser {
				t.Fatalf("short user_id prompt_cache_key = %q, want %q; body=%s", got, shortUser, built.Body)
			}
			expectLosses(t, lossStrings(built.Losses))

			// (b) > 64 chars metadata.user_id -> 64-char SHA-256 hex prompt_cache_key, 0 losses.
			req, _, err = p.in.Parse(context.Background(), ParseInput{
				Body: []byte(`{"model":"m","max_tokens":32,"metadata":{"user_id":"` + longUser + `"},"messages":[{"role":"user","content":"hi"}]}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			built, err = p.out.Build(context.Background(), req, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := gjson.GetBytes(built.Body, "prompt_cache_key").String(); got != longWant || len(got) != maxOpenAICacheKey {
				t.Fatalf("long user_id prompt_cache_key = %q (len %d), want %q; body=%s", got, len(got), longWant, built.Body)
			}
			expectLosses(t, lossStrings(built.Losses))

			// (c) Pre-populated SetSessionCacheKey("sticky-win") takes precedence over metadata.user_id.
			req, _, err = p.in.Parse(context.Background(), ParseInput{
				Body: []byte(`{"model":"m","max_tokens":32,"metadata":{"user_id":"` + shortUser + `"},"messages":[{"role":"user","content":"hi"}]}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			req.SetSessionCacheKey("sticky-win")
			built, err = p.out.Build(context.Background(), req, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := gjson.GetBytes(built.Body, "prompt_cache_key").String(); got != "sticky-win" {
				t.Fatalf("pre-populated cache key = %q, want sticky-win; body=%s", got, built.Body)
			}
			expectLosses(t, lossStrings(built.Losses))

			// Explicit empty Service.CacheKey struct still falls back to metadata.user_id.
			req, _, err = p.in.Parse(context.Background(), ParseInput{
				Body: []byte(`{"model":"m","max_tokens":32,"metadata":{"user_id":"` + shortUser + `"},"messages":[{"role":"user","content":"hi"}]}`),
			})
			if err != nil {
				t.Fatal(err)
			}
			req.Service.CacheKey = &Param{Name: ParamCacheKey, Value: ""}
			built, err = p.out.Build(context.Background(), req, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := gjson.GetBytes(built.Body, "prompt_cache_key").String(); got != shortUser {
				t.Fatalf("empty CacheKey struct prompt_cache_key = %q, want %q", got, shortUser)
			}

			// Empty / whitespace / null metadata.user_id never emits an empty prompt_cache_key.
			for _, rawMeta := range []string{`{"user_id":""}`, `{"user_id":"   \t\n  "}`, `{"user_id":null}`} {
				req, _, err = p.in.Parse(context.Background(), ParseInput{
					Body: []byte(`{"model":"m","max_tokens":32,"metadata":` + rawMeta + `,"messages":[{"role":"user","content":"hi"}]}`),
				})
				if err != nil {
					t.Fatalf("meta %s: %v", rawMeta, err)
				}
				built, err = p.out.Build(context.Background(), req, BuildOptions{})
				if err != nil {
					t.Fatalf("meta %s: %v", rawMeta, err)
				}
				if got := gjson.GetBytes(built.Body, "prompt_cache_key"); got.Exists() {
					t.Fatalf("meta %s emitted unexpected prompt_cache_key: %s", rawMeta, got.Raw)
				}
			}
		})
	}

	// Non-string metadata.user_id remains a RequestError at metadata.user_id.
	if _, _, _, err := canonConvert(t, pAnthropic, pResponses,
		`{"model":"m","max_tokens":32,"metadata":{"user_id":123},"messages":[{"role":"user","content":"hi"}]}`, Options{}); err == nil {
		t.Fatal("expected RequestError for non-string metadata.user_id")
	}

	// Static OpenAI user field must NOT be promoted to prompt_cache_key.
	j, _, lost := mustConvert(t, pChat, pResponses,
		`{"model":"m","user":"static-user","messages":[{"role":"user","content":"hi"}]}`, Options{})
	expectJSON(t, j, map[string]string{"user": "static-user", "!prompt_cache_key": ""})
	expectLosses(t, lost)

	// (d) anthropic.messages -> gemini.generate: no prompt_cache_key, still records other:metadata.user_id loss.
	j, _, lost = mustConvert(t, pAnthropic, ProtocolGemini,
		`{"model":"m","max_tokens":32,"metadata":{"user_id":"`+shortUser+`"},"messages":[{"role":"user","content":"hi"}]}`, Options{})
	expectJSON(t, j, map[string]string{"!prompt_cache_key": ""})
	expectLosses(t, lost, "other:metadata.user_id")
}

func TestResponsesToChat(t *testing.T) {
	j, _, lost := mustConvert(t, pResponses, pChat, `{
		"model": "m", "instructions": "sys", "max_output_tokens": 50, "prompt_cache_key": "k", "prompt_cache_retention": "24h",
		"reasoning": {"effort": "low", "summary": "detailed"}, "top_logprobs": 2, "stream": true,
		"text": {"format": {"type": "json_schema", "name": "o", "schema": {"type": "object"}, "strict": true}},
		"tools": [{"type": "custom", "name": "patch", "format": {"type": "grammar", "syntax": "lark", "definition": "d"}},
			{"type": "web_search", "search_context_size": "high"}],
		"tool_choice": {"type": "custom", "name": "patch"},
		"input": [
			{"role": "user", "content": [{"type": "input_text", "text": "hi", "prompt_cache_breakpoint": {"mode": "explicit"}}]},
			{"type": "message", "role": "assistant", "content": [{"type": "output_text", "text": "a"}]},
			{"type": "function_call", "call_id": "c1", "name": "f", "arguments": "{}"},
			{"type": "custom_tool_call", "call_id": "c2", "name": "patch", "input": "x"},
			{"type": "function_call_output", "call_id": "c1", "output": "r1"},
			{"type": "custom_tool_call_output", "call_id": "c2", "output": [{"type": "input_text", "text": "r2"}, {"type": "input_image", "image_url": "https://i"}]},
			{"type": "reasoning", "summary": []},
			{"role": "developer", "content": "late"}
		]}`, Options{UpstreamModel: "gpt-4o-search-preview"})
	expectJSON(t, j, map[string]string{
		"max_completion_tokens": "50", "prompt_cache_key": "k", "prompt_cache_retention": "24h", "reasoning_effort": "low",
		"logprobs": "true", "top_logprobs": "2", "stream_options.include_usage": "true",
		"response_format.type": "json_schema", "response_format.json_schema.name": "o",
		"tools.0.type": "custom", "tools.0.custom.format.grammar.syntax": "lark",
		"web_search_options.search_context_size": "high", "tool_choice.type": "custom", "tool_choice.custom.name": "patch",
		"messages.#": "7", "messages.0.content": "sys", "messages.1.content.0.prompt_cache_breakpoint.mode": "explicit",
		"messages.2.content": "a", "messages.2.tool_calls.#": "2", "messages.2.tool_calls.1.custom.input": "x",
		"messages.3.tool_call_id": "c1", "messages.4.content": "r2", "messages.5.role": "user",
		"messages.5.content.1.image_url.url": "https://i", "messages.6.role": "developer",
	})
	expectLosses(t, lost, "other:reasoning.summary", "reasoning:input[6]", "other:input[5].output[1]")
}

// TestChatToResponses pins what the pair does since it went through the IR
// (CONTRACTS §83.2): the system prompt, json_object, legacy functions and
// the OpenAI members both APIs share.
func TestChatToResponses(t *testing.T) {
	msgs := `[{"role": "system", "content": "A"}, {"role": "developer", "content": [{"type": "text", "text": "B"}]},
		{"role": "user", "content": "hi"}, {"role": "assistant", "content": "ok"}, {"role": "system", "content": "C"}, {"role": "user", "content": "go"}]`
	j, _, lost := mustConvert(t, pChat, pResponses, `{"model": "m", "stream": true, "messages": `+msgs+`,
		"moderation": {"enabled": true}, "prompt_cache_options": {"mode": "explicit"},
		"stream_options": {"include_usage": true, "include_obfuscation": false}}`, Options{})
	expectJSON(t, j, map[string]string{
		"instructions": "A\n\nB", "input.#": "4", "input.2.role": "developer", "input.2.content.0.text": "C",
		"moderation.enabled": "true", "prompt_cache_options.mode": "explicit", "stream_options.include_obfuscation": "false",
	})
	expectLosses(t, lost)

	// json_object: the upstream looks for "json" in the input messages only.
	j, _, _ = mustConvert(t, pChat, pResponses, `{"model": "m", "response_format": {"type": "json_object"}, "messages": `+msgs+`}`, Options{})
	// Nothing says json: a developer message does (CONVERT-MATRIX §9).
	expectJSON(t, j, map[string]string{"!instructions": "", "input.#": "7", "input.0.role": "developer", "input.0.content.0.text": jsonWordNote,
		"input.1.role": "developer", "input.1.content.0.text": "A", "input.2.role": "developer"})

	// Legacy function calling answers with one call.
	j, _, _ = mustConvert(t, pChat, pResponses, `{"model": "m", "functions": [{"name": "f"}], "messages": [{"role": "user", "content": "hi"}]}`, Options{})
	expectJSON(t, j, map[string]string{"parallel_tool_calls": "false"})
}

func TestToResponsesJSONObjectSystem(t *testing.T) {
	j, _, _ := mustConvert(t, "gemini.generate", pResponses, `{"systemInstruction": {"parts": [{"text": "Reply in JSON."}]},
		"generationConfig": {"responseMimeType": "application/json"}, "contents": [{"role": "user", "parts": [{"text": "Two colors."}]}]}`, Options{Model: "m"})
	expectJSON(t, j, map[string]string{"!instructions": "", "input.0.role": "developer", "input.0.content.0.text": "Reply in JSON.", "text.format.type": "json_object"})
}

// TestNothingLeftToConvert: what cannot be converted is left out, and a
// conversation with nothing left is no request (an upstream would answer
// something else, or refuse it).
func TestNothingLeftToConvert(t *testing.T) {
	for _, to := range []string{pResponses, pAnthropic, "gemini.generate"} {
		_, _, _, err := canonConvert(t, pChat, to, `{"model": "m", "messages": [{"role": "user", "content": [{"type": "video"}]}]}`, Options{})
		var re *RequestError
		if !errors.As(err, &re) || !strings.Contains(err.Error(), "nothing of the conversation") {
			t.Errorf("chat -> %s: %v, want a RequestError", to, err)
		}
	}
}

// TestOpenAICallArguments: an OpenAI upstream takes the arguments of a call
// as a JSON text: empty ones become {}, invalid ones {} with a tool loss.
func TestOpenAICallArguments(t *testing.T) {
	body := `{"model": "m", "tools": [{"type": "function", "function": {"name": "f"}}], "messages": [{"role": "user", "content": "x"},
		{"role": "assistant", "tool_calls": [{"id": "a", "type": "function", "function": {"name": "f", "arguments": "{\"a\":"}},
			{"id": "b", "type": "function", "function": {"name": "f", "arguments": ""}}]},
		{"role": "tool", "tool_call_id": "a", "content": "r"}, {"role": "tool", "tool_call_id": "b", "content": "r"}]}`
	j, _, lost := mustConvert(t, pChat, pResponses, body, Options{})
	expectJSON(t, j, map[string]string{"input.1.arguments": "{}", "input.2.arguments": "{}"})
	expectLosses(t, lost, "tool:messages[1].tool_calls[0].arguments")

	j, _, lost = mustConvert(t, pResponses, pChat, `{"model": "m", "tools": [{"type": "function", "name": "f"}], "input": [{"role": "user", "content": "x"},
		{"type": "function_call", "call_id": "a", "name": "f", "arguments": ""}, {"type": "function_call_output", "call_id": "a", "output": "r"}]}`, Options{})
	expectJSON(t, j, map[string]string{"messages.1.tool_calls.0.function.arguments": "{}"})
	expectLosses(t, lost)
}

func TestAnthropicSpeedMapping(t *testing.T) {
	const msgs = `"model":"m","max_tokens":16,"messages":[{"role":"user","content":"hi"}]`
	const pGemini = "gemini.generate"

	// Single speed values across Responses, Chat and Gemini.
	for _, tc := range []struct {
		name     string
		extra    string
		openTier string
		openLost []string
		gemLost  []string
	}{
		{"fast", `"speed":"fast"`, "priority", nil, []string{"other:speed"}},
		{"standard", `"speed":"standard"`, "", nil, nil},
		{"null", `"speed":null`, "", nil, nil},
		{"unknown", `"speed":"turbo"`, "", []string{"other:speed"}, []string{"other:speed"}},
		{"empty", `"speed":""`, "", []string{"other:speed"}, []string{"other:speed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := `{` + msgs + `,` + tc.extra + `}`
			for _, to := range []string{pResponses, pChat} {
				j, _, lost := mustConvert(t, pAnthropic, to, body, Options{})
				if tc.openTier == "" {
					expectJSON(t, j, map[string]string{"!service_tier": "", "!speed": ""})
				} else {
					expectJSON(t, j, map[string]string{"service_tier": tc.openTier, "!speed": ""})
				}
				expectLosses(t, lost, tc.openLost...)
			}
			j, _, lost := mustConvert(t, pAnthropic, pGemini, body, Options{})
			expectJSON(t, j, map[string]string{"!service_tier": "", "!speed": ""})
			expectLosses(t, lost, tc.gemLost...)
		})
	}

	// Non-string speed values fail with a RequestError on "speed".
	for _, bad := range []string{`123`, `true`, `false`, `{}`, `[]`} {
		for _, to := range []string{pResponses, pChat, pGemini} {
			_, _, _, err := canonConvert(t, pAnthropic, to, `{`+msgs+`,"speed":`+bad+`}`, Options{})
			var re *RequestError
			var ce *conversionError
			if !errors.As(err, &re) || !errors.As(err, &ce) || ce.path != "speed" {
				t.Errorf("speed=%s -> %s: err = %v, want RequestError at speed", bad, to, err)
			}
		}
	}

	// anthropic-beta: fast-mode-* header alone never triggers priority.
	inSide, _ := Builtin(pAnthropic)
	for _, body := range []string{
		`{` + msgs + `}`,
		`{` + msgs + `,"speed":"standard"}`,
		`{` + msgs + `,"speed":null}`,
	} {
		req, parsedLost, err := inSide.Inbound.Parse(context.Background(), ParseInput{
			Body:    []byte(body),
			Headers: map[string][]string{"Anthropic-Beta": {"fast-mode-2026-02-01"}},
		})
		if err != nil {
			t.Fatalf("parse %s: %v", body, err)
		}
		if req.Service.Tier != nil || len(parsedLost) != 0 {
			t.Fatalf("beta header without fast speed produced tier=%+v losses=%v", req.Service.Tier, parsedLost)
		}
		for _, to := range []string{pResponses, pChat} {
			outSide, _ := Builtin(to)
			built, err := outSide.Outbound.Build(context.Background(), req, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			expectJSON(t, gjson.ParseBytes(built.Body), map[string]string{"!service_tier": "", "!speed": ""})
		}
	}

	// Precedence and key-order independence when both speed and service_tier
	// are present (both JSON orders and both parser member call orders).
	for _, tc := range []struct {
		name     string
		tier     string
		speed    string
		wantTier string
		openLost []string
		gemLost  []string
	}{
		{"fast over auto", `"auto"`, `"fast"`, "priority", nil, []string{"other:speed"}},
		{"fast over standard_only", `"standard_only"`, `"fast"`, "priority", nil, []string{"other:speed"}},
		{"standard keeps auto", `"auto"`, `"standard"`, "auto", nil, []string{"other:service_tier"}},
		{"standard keeps standard_only", `"standard_only"`, `"standard"`, "default", nil, []string{"other:service_tier"}},
		{"null keeps standard_only", `"standard_only"`, `null`, "default", nil, []string{"other:service_tier"}},
		{"unknown speed keeps standard_only", `"standard_only"`, `"turbo"`, "default", []string{"other:speed"}, []string{"other:service_tier", "other:speed"}},
		{"fast over unknown service_tier", `"unknown"`, `"fast"`, "priority", []string{"other:service_tier"}, []string{"other:service_tier", "other:speed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodies := []string{
				`{` + msgs + `,"service_tier":` + tc.tier + `,"speed":` + tc.speed + `}`,
				`{` + msgs + `,"speed":` + tc.speed + `,"service_tier":` + tc.tier + `}`,
			}
			for _, body := range bodies {
				for _, to := range []string{pResponses, pChat} {
					j, _, lost := mustConvert(t, pAnthropic, to, body, Options{})
					expectJSON(t, j, map[string]string{"service_tier": tc.wantTier, "!speed": ""})
					expectLosses(t, lost, tc.openLost...)
				}
				j, _, lost := mustConvert(t, pAnthropic, pGemini, body, Options{})
				expectJSON(t, j, map[string]string{"!service_tier": "", "!speed": ""})
				expectLosses(t, lost, tc.gemLost...)
			}
		})
	}

	// Direct member() invocation in both orders proves independence even
	// without members()'s alphabetical sort.
	for _, speedFirst := range []bool{false, true} {
		for _, tier := range []string{"auto", "standard_only"} {
			var l losses
			p := &anthropicParser{c: &Request{Platform: PlatformAnthropic}, l: &l}
			calls := []struct {
				k string
				v any
			}{{"service_tier", tier}, {"speed", "fast"}}
			if speedFirst {
				calls[0], calls[1] = calls[1], calls[0]
			}
			for _, call := range calls {
				if err := p.member(call.k, call.v); err != nil {
					t.Fatal(err)
				}
			}
			if p.c.Service.Tier == nil || p.c.Service.Tier.Value != "priority" || p.c.Service.Tier.Path != "speed" || len(p.c.Ext) != 0 || len(l.list) != 0 {
				t.Fatalf("speedFirst=%v tier=%s: got tier=%+v ext=%+v losses=%v", speedFirst, tier, p.c.Service.Tier, p.c.Ext, l.list)
			}
		}
	}

	// IR -> Anthropic outbound never emits an invalid service_tier: "priority"
	// (nor maps OpenAI priority to Anthropic speed).
	req, _, err := inSide.Inbound.Parse(context.Background(), ParseInput{Body: []byte(`{` + msgs + `,"speed":"fast"}`)})
	if err != nil {
		t.Fatal(err)
	}
	built, err := inSide.Outbound.Build(context.Background(), req, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	expectJSON(t, gjson.ParseBytes(built.Body), map[string]string{"!service_tier": "", "!speed": ""})
	expectLosses(t, lossStrings(built.Losses), "other:speed")

	for _, from := range []string{pChat, pResponses} {
		in := `{"model":"claude-x","service_tier":"priority","messages":[{"role":"user","content":"hi"}]}`
		if from == pResponses {
			in = `{"model":"claude-x","service_tier":"priority","input":"hi"}`
		}
		j, _, lost := mustConvert(t, from, pAnthropic, in, Options{})
		expectJSON(t, j, map[string]string{"!service_tier": "", "!speed": ""})
		expectLosses(t, lost, "other:service_tier")
	}
}
