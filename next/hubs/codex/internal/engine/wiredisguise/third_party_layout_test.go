package wiredisguise

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/tidwall/gjson"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine/codexprim"
)

func textMessage(role, text string) string {
	partType := "input_text"
	if role == "assistant" {
		partType = "output_text"
	}
	return `{"type":"message","role":"` + role + `","content":[{"type":"` + partType + `","text":` + strconv.Quote(text) + `}]}`
}

func inputOf(items ...string) string { return `"input":[` + strings.Join(items, ",") + `]` }

// outline lists the items of input in order, each as its type or role, its content kinds and its text or call id.
func outline(input gjson.Result) []string {
	var out []string
	for _, item := range input.Array() {
		line := item.Get("type").Str
		if line == "message" {
			line = item.Get("role").Str
		}
		if line == "developer" {
			line += " " + item.Get("internal_chat_message_metadata_passthrough.content_item_kinds").Raw
		}
		for _, part := range item.Get("content").Array() {
			line += " " + part.Get("text").Str
		}
		if call := item.Get("call_id").Str; call != "" {
			line += " " + call
		}
		if output := item.Get("output"); output.Exists() {
			line += " " + output.Str
		}
		out = append(out, line)
	}
	return out
}

// Whatever a third-party request carries, it gets the third-party layout: the system prompt goes first as base
// instructions, and every other item follows once, in order, with its text as sent.
func TestThirdPartyLayout(t *testing.T) {
	const (
		system    = "Act as a reviewer.\n" + localText
		official  = "You are Codex, based on GPT-5.\n" + localText
		base      = `developer ["model.base_instructions"] ` + system
		developer = `developer ["generic.developer_instructions"] `
		user      = "user " + localText
		continued = `,"previous_response_id":"resp_1"`
		state     = `,"client_metadata":{"x-codex-turn-state":"ts"}`
		call      = `{"type":"function_call","call_id":"call_1","name":"f","arguments":"{}"}`
		output    = `{"type":"function_call_output","call_id":"call_1","output":"done"}`
		tools     = `{"type":"additional_tools","role":"developer","tools":[{"type":"namespace","name":"functions","description":"","tools":[{"type":"function","name":"f","description":"","strict":false,"parameters":{"type":"object","properties":{}}}]}]}`
	)
	enc := "gAAAAAB" + codexprim.ShortSHA256Hex("a", 32) + codexprim.ShortSHA256Hex("b", 32) + codexprim.ShortSHA256Hex("c", 32)
	compaction := `{"type":"compaction","encrypted_content":"` + enc + `"}`
	s, u, a := textMessage("system", system), textMessage("user", localText), textMessage("assistant", "ok")
	with := func(message, field string) string { return strings.TrimSuffix(message, "}") + "," + field + "}" }
	claim := `"internal_chat_message_metadata_passthrough":{"content_item_kinds":["model.base_instructions"]}`

	for _, tc := range []struct {
		name, fields string
		wsOnly       bool
		want         []string
	}{
		{name: "first turn", fields: inputOf(s, u), want: []string{base, user}},
		{name: "later turn", fields: inputOf(s, u, a, u), want: []string{base, user, "assistant ok", user}},
		{name: "later turn with turn state", fields: inputOf(s, u, a, u) + state, want: []string{base, user, "assistant ok", user}},
		{name: "image_generation tool_choice", fields: inputOf(s, u) + `,"tools":[{"type":"image_generation"}],"tool_choice":{"type":"image_generation"}`, want: []string{base, user}},
		{name: "system prompt in parts", fields: inputOf(`{"role":"system","content":[{"type":"input_text","text":`+strconv.Quote(system)+`},{"type":"input_text","text":"More."}]}`, u),
			want: []string{base, developer + "More.", user}},
		{name: "only a system prompt", fields: `"input":` + s, want: []string{base}},

		{name: "prewarm", wsOnly: true, fields: inputOf(s, u) + `,"generate":false`, want: []string{base, user}},
		{name: "continuation", wsOnly: true, fields: inputOf(s, u) + continued, want: []string{developer + system, user}},
		{name: "continuation with instructions", wsOnly: true, fields: `"instructions":` + strconv.Quote(system) + `,` + inputOf(u) + continued, want: []string{base, user}},
		{name: "continuation with a tool output only", wsOnly: true, fields: inputOf(output) + continued, want: []string{"function_call_output call_1 done"}},
		{name: "continuation with a tool output object", wsOnly: true, fields: `"input":` + output + continued, want: []string{"function_call_output call_1 done"}},
		{name: "continuation with turn state", wsOnly: true, fields: inputOf(output, u) + continued + state, want: []string{"function_call_output call_1 done", user}},

		{name: "compaction first", fields: inputOf(compaction, s, u), want: []string{"compaction", developer + system, user}},
		{name: "compaction after the system prompt", fields: inputOf(s, compaction, u), want: []string{base, "compaction", user}},
		{name: "compaction with instructions", fields: `"instructions":` + strconv.Quote(system) + `,` + inputOf(compaction, u), want: []string{base, "compaction", user}},
		{name: "encrypted message first", fields: inputOf(with(a, `"encrypted_content":"`+enc+`"`), s, u), want: []string{"assistant ok", developer + system, user}},
		{name: "encrypted system prompt", fields: inputOf(with(s, `"encrypted_content":"`+enc+`"`), u), want: []string{"developer  " + system, user}},
		{name: "function call first", fields: inputOf(call, output, u), want: []string{"function_call call_1", "function_call_output call_1 done", user}},

		{name: "additional_tools first", fields: inputOf(tools, s, u), want: []string{"additional_tools", developer + system, user}},
		{name: "additional_tools with instructions", fields: `"instructions":` + strconv.Quote(system) + `,` + inputOf(tools, u), want: []string{"additional_tools", base, user}},
		{name: "additional_tools without a system prompt", fields: inputOf(tools, u), want: []string{"additional_tools", user}},
		{name: "only additional_tools", fields: inputOf(tools), want: []string{"additional_tools"}},

		{name: "quoted official prompt", fields: inputOf(textMessage("developer", official), u), want: []string{developer + official, user}},
		{name: "quoted official prompt in a continuation", wsOnly: true, fields: inputOf(textMessage("developer", official), u) + continued, want: []string{developer + official, user}},
		{name: "claimed base instructions", fields: inputOf(with(textMessage("developer", system), claim), u), want: []string{developer + system, user}},
		{name: "system prompt with metadata", fields: inputOf(with(s, claim), u), want: []string{base, user}},
	} {
		for _, model := range []string{"gpt-6.2-astra", "gpt-5.4"} { // with and without Responses Lite
			for _, ws := range []bool{false, true} {
				if tc.wsOnly && !ws {
					continue
				}
				got := shapeClientTurn(t, nativeProtocol(ws), ws, nil, `{"model":"`+model+`",`+tc.fields+`}`)
				if sent := outline(got.Get("input")); !slices.Equal(sent, tc.want) {
					t.Errorf("%s (%s, ws=%v): sent %q, want %q", tc.name, model, ws, sent, tc.want)
				}
				if toolsSent := got.Get("input.0.tools").Raw; strings.HasPrefix(tc.want[0], "additional_tools") && toolsSent != gjson.Get(tools, "tools").Raw {
					t.Errorf("%s (%s, ws=%v): sent tools %s", tc.name, model, ws, toolsSent)
				}
			}
		}
	}
}

// The system prompt and the tools open every turn of a conversation with the same bytes, so the upstream can reuse its cache.
func TestThirdPartyTurnsShareTheirPrefix(t *testing.T) {
	s, u, a := textMessage("system", "Act as a reviewer."), textMessage("user", "hi"), textMessage("assistant", "ok")
	shape := func(fields string, headers map[string]string) gjson.Result {
		return shapeClientTurn(t, ProtocolResponsesWS, true, headers, `{"model":"gpt-6.2-astra","prompt_cache_key":"c1","tools":[{"type":"function","name":"f"}],`+fields+`}`)
	}
	first := shape(inputOf(s, u), nil)
	for name, turn := range map[string]gjson.Result{
		"prewarm":                shape(inputOf(s, u)+`,"generate":false`, nil),
		"later turn":             shape(inputOf(s, u, a, u), nil),
		"turn state header":      shape(inputOf(s, u, a, u), map[string]string{"x-codex-turn-state": "ts"}),
		"turn state in the body": shape(inputOf(s, u, a, u)+`,"client_metadata":{"x-codex-turn-state":"ts"}`, nil),
	} {
		for _, item := range []string{"input.0", "input.1"} {
			if got, want := turn.Get(item).Raw, first.Get(item).Raw; got != want {
				t.Errorf("%s: %s = %s, first turn %s", name, item, got, want)
			}
		}
	}
	if kinds := first.Get("input.1.internal_chat_message_metadata_passthrough.content_item_kinds.0").Str; kinds != "model.base_instructions" {
		t.Errorf("first turn: %s", first.Get("input").Raw)
	}
}

// A continuation carries only what is new, as in the official client: the Hub adds neither tools nor base instructions of
// its own. Those the caller repeats are sent again, in the form of the first turn.
func TestContinuationAddsNothing(t *testing.T) {
	const (
		system    = "Act as a reviewer."
		developer = `developer ["generic.developer_instructions"] ` + system
		base      = `developer ["model.base_instructions"] ` + system
		output    = `{"type":"function_call_output","call_id":"call_1","output":"done"}`
		sent      = "function_call_output call_1 done"
		tools     = `"tools":[{"type":"function","name":"f","parameters":{"type":"object","properties":{}}}],`
		repeated  = `"instructions":"` + system + `",`
	)
	u := userInput("hi")
	for _, tc := range []struct {
		name, fields string
		want         []string
	}{
		{"user message", inputOf(u), []string{"user hi"}},
		{"tool output", inputOf(output), []string{sent}},
		{"nothing new", inputOf(), nil},
		{"system message first", inputOf(textMessage("system", system), u), []string{developer, "user hi"}},
		{"developer message first", inputOf(textMessage("developer", system), u), []string{developer, "user hi"}},
		{"only a system message", `"input":` + textMessage("system", system), []string{developer}},
		{"repeated tools", tools + inputOf(u), []string{"additional_tools", "user hi"}},
		{"repeated instructions", repeated + inputOf(output, u), []string{base, sent, "user hi"}},
		{"both repeated, system message first", tools + repeated + inputOf(textMessage("system", system), u), []string{"additional_tools", base, developer, "user hi"}},
	} {
		for name, headers := range map[string]map[string]string{"third party": nil, "turn state": {"x-codex-turn-state": "ts"}, "official": {"x-codex-window-id": "w"}} {
			got := shapeClientTurn(t, ProtocolResponsesWS, true, headers, `{"model":"gpt-6.2-astra","previous_response_id":"resp_1",`+tc.fields+`}`)
			if items := outline(got.Get("input")); !slices.Equal(items, tc.want) || got.Get("tools").Exists() {
				t.Errorf("%s (%s): sent %q, want %q; tools %s", tc.name, name, items, tc.want, got.Get("tools").Raw)
			}
		}
	}
}

// A developer message is never taken for the system prompt, whoever sends it and on whichever frame.
func TestDeveloperMessageStaysInPlace(t *testing.T) {
	want := []string{`developer ["generic.developer_instructions"] Act as a reviewer.`, "user hi"}
	for _, headers := range []map[string]string{nil, {"x-codex-turn-state": "ts"}, {"x-codex-window-id": "w"}} {
		for _, frame := range []string{"", `,"generate":false`, `,"previous_response_id":"resp_1"`, `,"tool_choice":{"type":"image_generation"}`} {
			for _, ws := range []bool{false, true} {
				got := shapeClientTurn(t, nativeProtocol(ws), ws, headers,
					`{"model":"gpt-6.2-astra",`+inputOf(textMessage("developer", "Act as a reviewer."), userInput("hi"))+frame+`}`)
				if items := outline(got.Get("input")); !slices.Equal(items, want) {
					t.Errorf("%v%s (ws=%v): sent %q", headers, frame, ws, items)
				}
			}
		}
	}
}
