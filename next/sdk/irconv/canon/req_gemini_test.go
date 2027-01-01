package canon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// convertWith runs the request side of a built-in pair.
func convertWith(t *testing.T, from, to, body string, opt Options) (jobject, []Loss, error) {
	t.Helper()
	if p, ok := assembled(from, to); ok {
		var l losses
		out, _, err := p.convert([]byte(body), opt, &l)
		if err != nil {
			return nil, nil, err
		}
		o, err := decodeJObject(out, "out")
		if err != nil {
			t.Fatal(err)
		}
		return o, l.sorted(), nil
	}
	t.Fatalf("no pair %s -> %s", from, to)
	return nil, nil, nil
}

func jsonOf(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestGeminiThinking(t *testing.T) {
	cases := []struct {
		model, effort string
		budget        int64
		off           bool
		visible       bool
		want          string
	}{
		{"gemini-2.5-flash", "minimal", 0, false, true, `{"includeThoughts":true,"thinkingBudget":0}`},
		{"models/gemini-2.5-pro", "none", 0, false, true, `{"thinkingBudget":128}`},
		{"gemini-2.5-flash", "xhigh", 0, false, false, `{"thinkingBudget":-1}`},
		{"gemini-3-flash-preview", "medium", 0, false, true, `{"includeThoughts":true,"thinkingLevel":"medium"}`},
		{"gemini-3-pro-preview", "medium", 0, false, true, `{"includeThoughts":true,"thinkingLevel":"high"}`},
		{"gemini-3-pro-preview", "minimal", 0, false, false, `{"thinkingLevel":"low"}`},
		{"gemini-3-flash-preview", "xhigh", 0, false, false, `{"thinkingLevel":"high"}`},
		{"gemini-3-flash-preview", "", 0, false, true, `{"includeThoughts":true}`},
		// A client budget goes through on 2.x, clamped to the model's range
		// (SB-4); on 3.x the effort it implies picks the level.
		{"gemini-2.5-flash", "low", 2000, false, true, `{"includeThoughts":true,"thinkingBudget":2000}`},
		{"gemini-2.5-flash", "medium", 5000, false, true, `{"includeThoughts":true,"thinkingBudget":5000}`},
		{"gemini-2.5-flash", "high", 31999, false, true, `{"includeThoughts":true,"thinkingBudget":24576}`},
		{"gemini-2.5-pro", "high", 31999, false, true, `{"includeThoughts":true,"thinkingBudget":31999}`},
		{"gemini-2.5-pro", "low", 64, false, true, `{"includeThoughts":true,"thinkingBudget":128}`},
		{"gemini-2.5-flash-lite", "low", 100, false, true, `{"includeThoughts":true,"thinkingBudget":512}`},
		{"gemini-3-flash-preview", "low", 2000, false, true, `{"includeThoughts":true,"thinkingLevel":"low"}`},
		// Thinking turned off (SB-5): budget 0, Pro's smallest, the lowest
		// level; never visible.
		{"gemini-2.5-flash", "", 0, true, true, `{"thinkingBudget":0}`},
		{"gemini-2.5-pro", "", 0, true, true, `{"thinkingBudget":128}`},
		{"gemini-3-flash-preview", "", 0, true, false, `{"thinkingLevel":"minimal"}`},
		{"gemini-3-pro-preview", "", 0, true, false, `{"thinkingLevel":"low"}`},
		// Models without thinking (1.x, 2.0) get no thinkingConfig, on and
		// off alike.
		{"gemini-2.0-flash", "high", 0, false, true, `null`},
		{"gemini-1.5-pro", "", 0, true, false, `null`},
		{"models/gemini-2.0-flash-lite", "", 0, true, false, `null`},
		// Names of no version: the -latest aliases are Gemini 3, Gemma and
		// custom names take a budget like 2.x.
		{"gemini-flash-latest", "low", 0, false, false, `{"thinkingLevel":"low"}`},
		{"gemini-pro-latest", "", 0, true, false, `{"thinkingLevel":"low"}`},
		{"gemma-3-27b-it", "low", 0, false, false, `{"thinkingBudget":1024}`},
		{"my-gemini", "", 0, true, false, `{"thinkingBudget":0}`},
	}
	for _, c := range cases {
		var r *Reasoning
		if c.effort != "" {
			r = &Reasoning{Path: "reasoning_effort", Effort: c.effort, Budget: c.budget}
		}
		off := ""
		if c.off {
			off = "thinking"
		}
		var l losses
		if got := jsonOf(t, geminiThinking(c.model, r, off, c.visible, &l)); got != c.want {
			t.Errorf("%s %s/%d off=%v: got %s, want %s", c.model, c.effort, c.budget, c.off, got, c.want)
		}
	}
	var l losses
	if got := geminiThinking("gemini-2.0-flash", &Reasoning{Path: "p", Effort: "high"}, "", true, &l); got != nil || len(l.list) != 1 {
		t.Errorf("effort on 2.0: got %v, losses %v", got, l.list)
	}
	// "none" asks for what a model without thinking does anyway: no loss.
	for _, model := range []string{"gemini-2.0-flash", "gemini-1.5-pro"} {
		l = losses{}
		if got := geminiThinking(model, &Reasoning{Path: "p", Effort: "none"}, "", true, &l); got != nil || len(l.list) != 0 {
			t.Errorf("none on %s: got %v, losses %v", model, got, l.list)
		}
	}
	// Through the chat -> gemini converter too: no loss a strict policy
	// would refuse.
	conv, _ := Default().Resolve("openai.chat", "gemini.generate")
	bound, out, err := conv.Prepare([]byte(`{"model":"gemini-2.0-flash","reasoning_effort":"none","messages":[{"role":"user","content":"hi"}]}`), Options{})
	if err != nil || strings.Contains(string(out), "thinkingConfig") || len(Losses(bound)) != 0 {
		t.Errorf("chat none on 2.0: %s %v, losses %v", out, err, Losses(bound))
	}
	l = losses{}
	if got := geminiThinking("gemini-3-flash", &Reasoning{Path: "p", Effort: "max"}, "", false, &l); got != nil || len(l.list) != 1 {
		t.Errorf("unknown effort: got %v, losses %v", got, l.list)
	}
}

func TestReadGeminiThinking(t *testing.T) {
	cases := map[string]string{
		`{"thinkingLevel":"HIGH"}`: "high",
		`{"thinking_budget":-1}`:   "medium",
		`{"thinkingBudget":1024}`:  "low",
		`{"thinkingBudget":8000}`:  "medium",
		`{"thinkingBudget":20000}`: "high",
		`{"thinkingBudget":0}`:     "",
		`{"includeThoughts":true}`: "",
	}
	for in, want := range cases {
		v, _ := decodeJObject([]byte(in), "x")
		var l losses
		r, err := readGeminiThinking(v, "thinkingConfig", &l)
		if err != nil {
			t.Fatalf("%s: %v", in, err)
		}
		got := ""
		if r != nil {
			got = r.Effort
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

func TestOpenAPISchema(t *testing.T) {
	in, _ := decodeJObject([]byte(`{"type":"OBJECT","propertyOrdering":["a"],"properties":{
		"a":{"type":"STRING","nullable":true,"enum":["x"]},
		"b":{"type":"ARRAY","items":{"type":"INTEGER"}},
		"c":{"anyOf":[{"type":"NUMBER"},{"type":"BOOLEAN","nullable":true}]}},"required":["a"]}`), "s")
	var l losses
	got := jsonOf(t, openAPISchema(in, "parameters", &l))
	want := `{"properties":{"a":{"enum":["x"],"type":["string","null"]},"b":{"items":{"type":"integer"},"type":"array"},` +
		`"c":{"anyOf":[{"type":"number"},{"type":["boolean","null"]}]}},"required":["a"],"type":"object"}`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	if want := []Loss{{Category: LossOther, Path: "parameters.propertyOrdering"}}; !reflect.DeepEqual(l.sorted(), want) {
		t.Errorf("losses %v", l.sorted())
	}
}

func TestCamelize(t *testing.T) {
	o := jobject{"system_instruction": 1, "generationConfig": 2, "generation_config": 3, "_private": 4}
	camelize(o)
	if want := (jobject{"systemInstruction": 1, "generationConfig": 2, "_private": 4}); !reflect.DeepEqual(o, want) {
		t.Errorf("got %v", o)
	}
}

func TestUserTextParts(t *testing.T) {
	gif := "data:image/gif;base64,R0lG"
	got := jsonOf(t, userTextParts("a ![x](data:image/png;base64,AAAA) b ![y]("+gif+")"))
	want := `[{"text":"a "},{"inlineData":{"data":"AAAA","mimeType":"image/png"}},{"text":" b ![y](` + gif + `)"}]`
	if got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
}

// fakeFetch serves media by URL as type;data and fails other URLs,
// recording what it was asked for.
func fakeFetch(media map[string]string, asked *[]string) MediaFetcher {
	return func(_ context.Context, url string) (string, string, error) {
		*asked = append(*asked, url)
		m, ok := media[url]
		if !ok {
			return "", "", errors.New("status 404")
		}
		mt, data, _ := strings.Cut(m, ";")
		return mt, data, nil
	}
}

func TestChatToGeminiMedia(t *testing.T) {
	// http(s) media is downloaded and inlined, typed by what the download
	// reports unless that is generic; gs:// and Files API URIs go as
	// fileData. Media Gemini cannot take is left out with an image loss
	// instead of failing the request.
	var asked []string
	fetch := fakeFetch(map[string]string{
		"https://example.com/a.png?x=1":                                        "image/png;UE5H",
		"https://example.com/s3.jpg":                                           "binary/octet-stream;SlBH",
		"https://example.com/login.png":                                        "text/html;PGh0bWw+",
		"https://example.com/anim.png":                                         "image/gif;R0lG",
		"https://example.com/blob":                                             "application/octet-stream;Qk9C",
		"https://generativelanguage.googleapis.com.example.com/v1beta/files/x": "image/webp;V0VC",
	}, &asked)
	urls := []string{
		"https://example.com/a.png?x=1",                                        // 0 reported type
		"https://example.com/s3.jpg",                                           // 1 generic: extension
		"https://example.com/login.png",                                        // 2 specific, not taken
		"https://example.com/anim.png",                                         // 3 GIF
		"https://example.com/blob",                                             // 4 generic, no extension
		"https://example.com/missing.png",                                      // 5 download fails
		"gs://bucket/doc.pdf",                                                  // 6 gs://, typed by extension
		"gs://bucket/blob",                                                     // 7 gs:// of no type
		"https://generativelanguage.googleapis.com/v1beta/files/abc",           // 8 Files API
		"https://generativelanguage.googleapis.com.example.com/v1beta/files/x", // 9 look-alike host
		"ftp://example.com/a.png",                                              // 10
		"data:image/gif;base64,R0lG",                                           // 11
	}
	var content []string
	for _, u := range urls {
		content = append(content, `{"type":"image_url","image_url":{"url":"`+u+`"}}`)
	}
	body := `{"model":"gemini-2.5-flash","messages":[{"role":"user","content":[` + strings.Join(content, ",") +
		`,{"type":"text","text":"what"}]}]}`
	out, lost, err := convertWith(t, pChat, "gemini.generate", body, Options{Fetch: fetch})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"parts":[{"inlineData":{"data":"UE5H","mimeType":"image/png"}},{"inlineData":{"data":"SlBH","mimeType":"image/jpeg"}},` +
		`{"fileData":{"fileUri":"gs://bucket/doc.pdf","mimeType":"application/pdf"}},` +
		`{"fileData":{"fileUri":"https://generativelanguage.googleapis.com/v1beta/files/abc"}},` +
		`{"inlineData":{"data":"V0VC","mimeType":"image/webp"}},{"text":"what"}],"role":"user"}]`
	if got := jsonOf(t, out["contents"]); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	var wantLost []Loss
	for _, i := range []int{10, 11, 2, 3, 4, 5, 7} { // losses sort by path
		wantLost = append(wantLost, Loss{Category: LossImage, Path: fmt.Sprintf("messages[0].content[%d]", i)})
	}
	if !reflect.DeepEqual(lost, wantLost) {
		t.Errorf("losses %v", lost)
	}
	if want := urls[:6]; !reflect.DeepEqual(asked[:6], want) || len(asked) != 7 || asked[6] != urls[9] {
		t.Errorf("downloaded %v", asked)
	}
	// Without a fetcher http(s) media is left out too.
	if _, lost, err := convertWith(t, pChat, "gemini.generate", body, Options{}); err != nil || len(lost) != 10 {
		t.Errorf("no fetcher: %v %v", lost, err)
	}
}

func TestChatToGeminiToolResults(t *testing.T) {
	body := func(model string) string {
		return `{"model":"` + model + `","messages":[
		{"role":"user","content":"hi"},
		{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"not json"}}]},
		{"role":"tool","tool_call_id":"c1","content":[{"type":"text","text":"done"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]},
		{"role":"tool","tool_call_id":"c9","content":"orphan"}]}`
	}
	out, lost, err := convertWith(t, pChat, "gemini.generate", body("gemini-2.5-flash"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	// The result of no call becomes user text naming its call (SB-7).
	want := `[{"parts":[{"text":"hi"}],"role":"user"},` +
		`{"parts":[{"functionCall":{"args":{},"id":"c1","name":"f"},"thoughtSignature":"skip_thought_signature_validator"}],"role":"model"},` +
		`{"parts":[{"functionResponse":{"id":"c1","name":"f","response":{"output":"done"}}},{"text":"Tool result for call c9:\norphan"}],"role":"user"}]`
	if got := jsonOf(t, out["contents"]); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	wantLost := []Loss{{Category: LossTool, Path: "messages[1].tool_calls[0]"},
		{Category: LossImage, Path: "messages[2].content[1]"}, {Category: LossOther, Path: "messages[3]"}}
	if !reflect.DeepEqual(lost, wantLost) {
		t.Errorf("losses %v", lost)
	}
	out, _, err = convertWith(t, pChat, "gemini.generate", body("gemini-3-pro-preview"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := jsonOf(t, out["contents"]); !strings.Contains(got, `"parts":[{"inlineData"`) {
		t.Errorf("Gemini 3 keeps the result image: %s", got)
	}
}

func TestGeminiToolConfig(t *testing.T) {
	cases := map[string]string{
		`{"mode":"ANY"}`: `"required"`,
		`{"mode":"ANY","allowedFunctionNames":["f"]}`:       `{"function":{"name":"f"},"type":"function"}`,
		`{"mode":"ANY","allowed_function_names":["f","g"]}`: `{"allowed_tools":{"mode":"required","tools":[{"function":{"name":"f"},"type":"function"},{"function":{"name":"g"},"type":"function"}]},"type":"allowed_tools"}`,
		`{"mode":"AUTO","allowedFunctionNames":["f"]}`:      `{"allowed_tools":{"mode":"auto","tools":[{"function":{"name":"f"},"type":"function"}]},"type":"allowed_tools"}`,
		`{"mode":"NONE","allowedFunctionNames":["f"]}`:      `"none"`,
		`{"mode":"VALIDATED"}`:                              `"auto"`,
	}
	for cfg, want := range cases {
		body := `{"contents":[{"parts":[{"text":"hi"}]}],"tools":[{"functionDeclarations":[{"name":"f"},{"name":"g"}]}],
			"toolConfig":{"functionCallingConfig":` + cfg + `}}`
		out, _, err := convertWith(t, "gemini.generate", pChat, body, Options{Model: "gpt-5"})
		if err != nil {
			t.Fatalf("%s: %v", cfg, err)
		}
		if got := jsonOf(t, out["tool_choice"]); got != want {
			t.Errorf("%s: got %s, want %s", cfg, got, want)
		}
	}
}

func TestGeminiToChatFunctionResponses(t *testing.T) {
	body := `{"contents":[
		{"role":"model","parts":[{"functionCall":{"id":"x1","name":"f","args":{"a":"<b>"}}},{"functionCall":{"name":"f","args":{}}}]},
		{"role":"user","parts":[{"text":"before"},{"functionResponse":{"name":"f","response":{"error":"boom"}}},
			{"functionResponse":{"id":"x1","name":"f","response":{"output":"ok"}}},{"functionResponse":{"name":"g","response":{}}}]}]}`
	out, lost, err := convertWith(t, pGeminiStream, pChat, body, Options{Model: "gpt-5", Stream: true})
	if err != nil {
		t.Fatal(err)
	}
	msgs := jsonOf(t, out["messages"])
	if args := out["messages"].([]any)[0].(jobject)["tool_calls"].([]any)[0].(jobject)["function"].(jobject)["arguments"]; args != `{"a":"<b>"}` {
		t.Errorf("arguments %v", args)
	}
	for _, want := range []string{`"content":"boom","role":"tool","tool_call_id":"call_`,
		`"content":"ok","role":"tool","tool_call_id":"x1"`,
		// The response to no call is user content, with the text of its turn.
		`{"content":[{"text":"before","type":"text"},{"text":"Tool result:\n{}","type":"text"}],"role":"user"}`} {
		if !strings.Contains(msgs, want) {
			t.Errorf("messages lack %s: %s", want, msgs)
		}
	}
	if out["stream"] != true || out["model"] != "gpt-5" {
		t.Errorf("model and stream come from the endpoint: %v %v", out["model"], out["stream"])
	}
	wantLost := []Loss{{Category: LossOther, Path: "contents[1].parts[1].functionResponse.response.error"},
		{Category: LossOther, Path: "contents[1].parts[3]"}}
	if !reflect.DeepEqual(lost, wantLost) {
		t.Errorf("losses %v", lost)
	}
}

// anthropicToGemini converts an Anthropic request the way the direct
// anthropic.messages -> gemini.* pair does.
func anthropicToGemini(t *testing.T, body string, opt Options) (jobject, []Loss) {
	t.Helper()
	p, _ := assembled(ProtocolAnthropic, ProtocolGemini)
	var l losses
	out, _, err := p.convert([]byte(body), opt, &l)
	if err != nil {
		t.Fatal(err)
	}
	o, err := decodeJObject(out, "out")
	if err != nil {
		t.Fatal(err)
	}
	return o, l.sorted()
}

// TestAnthropicToGeminiParams: what the composed path lost in its first hop
// (SB-1 is_error, SB-2 stop_sequences, SB-3 top_k) reaches Gemini.
func TestAnthropicToGeminiParams(t *testing.T) {
	out, lost := anthropicToGemini(t, `{"model":"gemini-2.5-flash","max_tokens":256,"top_k":40,"temperature":0.3,
		"stop_sequences":["</answer>","END"],
		"tools":[{"name":"read","input_schema":{"type":"object"}}],
		"messages":[{"role":"user","content":"go"},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"read","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","is_error":true,"content":"permission denied"}]}]}`, Options{})
	if got, want := jsonOf(t, out["generationConfig"]), `{"maxOutputTokens":256,"stopSequences":["\u003c/answer\u003e","END"],"temperature":0.3,"topK":40}`; got != want {
		t.Errorf("generationConfig %s\nwant %s", got, want)
	}
	if got := jsonOf(t, out["contents"]); !strings.Contains(got, `"response":{"error":"permission denied"}`) {
		t.Errorf("is_error result: %s", got)
	}
	if len(lost) != 0 {
		t.Errorf("losses %v", lost)
	}
}

// TestAnthropicToGeminiThinking: the client's budget goes through (SB-4),
// disabled turns thinking off (SB-5), and the generation is the upstream
// model's, not the client's (SB-6).
func TestAnthropicToGeminiThinking(t *testing.T) {
	body := func(model, thinking string) string {
		return `{"model":"` + model + `","max_tokens":32000,"thinking":` + thinking + `,"messages":[{"role":"user","content":"hi"}]}`
	}
	cases := []struct {
		name, model, upstream, thinking, want string
	}{
		{"budget below 2048 kept", "gemini-2.5-flash", "", `{"type":"enabled","budget_tokens":2000}`, `{"includeThoughts":true,"thinkingBudget":2000}`},
		{"budget kept", "gemini-2.5-flash", "", `{"type":"enabled","budget_tokens":5000}`, `{"includeThoughts":true,"thinkingBudget":5000}`},
		{"budget clamped", "gemini-2.5-flash", "", `{"type":"enabled","budget_tokens":31999}`, `{"includeThoughts":true,"thinkingBudget":24576}`},
		{"disabled flash", "gemini-2.5-flash", "", `{"type":"disabled"}`, `{"thinkingBudget":0}`},
		{"disabled pro", "gemini-2.5-pro", "", `{"type":"disabled"}`, `{"thinkingBudget":128}`},
		{"disabled 3", "gemini-3-flash-preview", "", `{"type":"disabled"}`, `{"thinkingLevel":"minimal"}`},
		{"level from budget", "gemini-3-flash-preview", "", `{"type":"enabled","budget_tokens":5000}`, `{"includeThoughts":true,"thinkingLevel":"medium"}`},
		{"mapped to 2.5", "claude-sonnet-4-5", "gemini-2.5-flash", `{"type":"enabled","budget_tokens":4000}`, `{"includeThoughts":true,"thinkingBudget":4000}`},
		{"mapped to 3", "claude-sonnet-4-5", "gemini-3-pro-preview", `{"type":"enabled","budget_tokens":4000}`, `{"includeThoughts":true,"thinkingLevel":"high"}`},
		{"enabled 2.0", "gemini-2.0-flash", "", `{"type":"enabled","budget_tokens":4000}`, `null`},
		{"disabled 2.0", "gemini-2.0-flash", "", `{"type":"disabled"}`, `null`},
		{"disabled latest alias", "gemini-flash-latest", "", `{"type":"disabled"}`, `{"thinkingLevel":"minimal"}`},
	}
	for _, c := range cases {
		out, _ := anthropicToGemini(t, body(c.model, c.thinking), Options{UpstreamModel: c.upstream})
		gc, _ := out["generationConfig"].(map[string]any)
		if got := jsonOf(t, gc["thinkingConfig"]); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
	// An explicit output_config.effort wins over thinking disabled, which
	// keeps the thoughts unseen.
	out, _ := anthropicToGemini(t, `{"model":"gemini-2.5-flash","max_tokens":100,"thinking":{"type":"disabled"},
		"output_config":{"effort":"high"},"messages":[{"role":"user","content":"hi"}]}`, Options{})
	if got := jsonOf(t, out["generationConfig"].(map[string]any)["thinkingConfig"]); got != `{"thinkingBudget":24576}` {
		t.Errorf("effort over disabled: %s", got)
	}
	// Media in a function response only on Gemini 3 and later, judged by the
	// upstream model.
	img := `{"model":"claude-sonnet-4-5","max_tokens":100,"messages":[{"role":"user","content":"go"},
		{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"shot","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":[{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}]}`
	out, lost := anthropicToGemini(t, img, Options{UpstreamModel: "gemini-2.5-flash"})
	if got := jsonOf(t, out["contents"]); strings.Contains(got, "inlineData") || len(lost) != 1 || lost[0].Category != LossImage {
		t.Errorf("2.5 upstream: %s, losses %v", got, lost)
	}
	out, _ = anthropicToGemini(t, img, Options{UpstreamModel: "gemini-3-pro-preview"})
	if got := jsonOf(t, out["contents"]); !strings.Contains(got, `"parts":[{"inlineData"`) {
		t.Errorf("3 upstream: %s", got)
	}
}

// TestAnthropicToGeminiHistory: the conversation is shaped the way Gemini
// validates it (P1-5).
func TestAnthropicToGeminiHistory(t *testing.T) {
	cases := []struct {
		name, msgs, want string
		lost             []Loss
	}{{
		name: "unanswered call gets an error result",
		msgs: `{"role":"user","content":"ls"},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash","input":{"cmd":"ls"}}]},
			{"role":"user","content":"never mind"}`,
		want: `[{"parts":[{"text":"ls"}],"role":"user"},` +
			`{"parts":[{"functionCall":{"args":{"cmd":"ls"},"id":"t1","name":"bash"},"thoughtSignature":"skip_thought_signature_validator"}],"role":"model"},` +
			`{"parts":[{"functionResponse":{"id":"t1","name":"bash","response":{"error":"` + missingToolResult + `"}}},{"text":"never mind"}],"role":"user"}]`,
	}, {
		name: "last turn's calls answered too",
		msgs: `{"role":"user","content":"ls"},
			{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash","input":{}}]}`,
		want: `[{"parts":[{"text":"ls"}],"role":"user"},` +
			`{"parts":[{"functionCall":{"args":{},"id":"t1","name":"bash"},"thoughtSignature":"skip_thought_signature_validator"}],"role":"model"},` +
			`{"parts":[{"functionResponse":{"id":"t1","name":"bash","response":{"error":"` + missingToolResult + `"}}}],"role":"user"}]`,
	}, {
		name: "scattered parallel results merged in call order, a repeat is dropped",
		msgs: `{"role":"user","content":"go"},
			{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"f","input":{}},{"type":"tool_use","id":"b","name":"g","input":{}}]},
			{"role":"user","content":[{"type":"text","text":"note"},{"type":"tool_result","tool_use_id":"b","content":"B"}]},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"A"},{"type":"tool_result","tool_use_id":"a","content":"A2"}]}`,
		want: `[{"parts":[{"text":"go"}],"role":"user"},` +
			`{"parts":[{"functionCall":{"args":{},"id":"a","name":"f"},"thoughtSignature":"skip_thought_signature_validator"},{"functionCall":{"args":{},"id":"b","name":"g"}}],"role":"model"},` +
			`{"parts":[{"functionResponse":{"id":"a","name":"f","response":{"output":"A"}}},{"functionResponse":{"id":"b","name":"g","response":{"output":"B"}}},` +
			`{"text":"note"}],"role":"user"}]`,
		lost: []Loss{{Category: LossTool, Path: "messages[3].content[1]"}},
	}, {
		name: "orphan and late results become user text (SB-7)",
		msgs: `{"role":"user","content":[{"type":"tool_result","tool_use_id":"gone","is_error":true,"content":"boom"},{"type":"text","text":"continue"}]},
			{"role":"assistant","content":"ok"},
			{"role":"user","content":[{"type":"tool_result","tool_use_id":"gone","content":[{"type":"text","text":"late"},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}`,
		want: `[{"parts":[{"text":"Tool result for call gone (error):\nboom"},{"text":"continue"}],"role":"user"},` +
			`{"parts":[{"text":"ok","thoughtSignature":"skip_thought_signature_validator"}],"role":"model"},` +
			`{"parts":[{"text":"Tool result for call gone:\nlate"},{"inlineData":{"data":"AAAA","mimeType":"image/png"}}],"role":"user"}]`,
		lost: []Loss{{Category: LossOther, Path: "messages[0].content[0]"}, {Category: LossOther, Path: "messages[2].content[0]"}},
	}, {
		name: "a conversation starting with the assistant gets a user turn",
		msgs: `{"role":"assistant","content":"Earlier summary"},{"role":"user","content":"continue"}`,
		want: `[{"parts":[{"text":"` + historyStartText + `"}],"role":"user"},` +
			`{"parts":[{"text":"Earlier summary","thoughtSignature":"skip_thought_signature_validator"}],"role":"model"},` +
			`{"parts":[{"text":"continue"}],"role":"user"}]`,
	}}
	for _, c := range cases {
		out, lost := anthropicToGemini(t, `{"model":"gemini-2.5-flash","max_tokens":100,"messages":[`+c.msgs+`]}`, Options{})
		got := jsonOf(t, out["contents"])
		if got != c.want {
			t.Errorf("%s:\ngot  %s\nwant %s", c.name, got, c.want)
		}
		if !reflect.DeepEqual(lost, c.lost) {
			t.Errorf("%s: losses %v", c.name, lost)
		}
		var contents []geminiContent
		if err := json.Unmarshal([]byte(got), &contents); err != nil {
			t.Fatal(err)
		}
		for i := range contents {
			if want := []string{"user", "model"}[i%2]; contents[i].Role != want {
				t.Errorf("%s: turn %d is %s, turns must alternate from user", c.name, i, contents[i].Role)
			}
		}
	}
}

// TestAnthropicToGeminiMedia: an unsupported image is left out, not the
// request (SB-8); URL images and documents are downloaded and go inline,
// typed by the declared type or extension when the download's is generic;
// media that fails to download is left out too.
func TestAnthropicToGeminiMedia(t *testing.T) {
	var asked []string
	fetch := fakeFetch(map[string]string{
		"https://example.com/cat.jpg": "application/octet-stream;Q0FU",
		"https://example.com/report":  "application/unknown;UERG",
	}, &asked)
	// A URL document is a PDF; a user turn whose media are all left out gets
	// a placeholder text (Gemini rejects a turn without parts).
	out, lost := anthropicToGemini(t, `{"model":"gemini-2.5-flash","max_tokens":100,"messages":[{"role":"user","content":[
		{"type":"image","source":{"type":"base64","media_type":"image/gif","data":"R0lGODlhAQABAAAAACw="}},
		{"type":"image","source":{"type":"url","url":"https://example.com/cat.jpg"}},
		{"type":"document","source":{"type":"url","url":"https://example.com/report"}},
		{"type":"text","text":"describe"}]},
		{"role":"assistant","content":"ok"},
		{"role":"user","content":[{"type":"image","source":{"type":"url","url":"https://example.com/gone.png"}}]}]}`,
		Options{Fetch: fetch})
	want := `[{"parts":[{"inlineData":{"data":"Q0FU","mimeType":"image/jpeg"}},` +
		`{"inlineData":{"data":"UERG","mimeType":"application/pdf"}},{"text":"describe"}],"role":"user"},` +
		`{"parts":[{"text":"ok","thoughtSignature":"skip_thought_signature_validator"}],"role":"model"},` +
		`{"parts":[{"text":"[unsupported media omitted]"}],"role":"user"}]`
	if got := jsonOf(t, out["contents"]); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if want := []Loss{{Category: LossImage, Path: "messages[0].content[0]"}, {Category: LossImage, Path: "messages[2].content[0]"}}; !reflect.DeepEqual(lost, want) {
		t.Errorf("losses %v", lost)
	}
}

// TestGeminiRestoredSignature: a signature restored on a part is written
// instead of the bypass (the round trip's request side).
func TestGeminiRestoredSignature(t *testing.T) {
	own := Signer{Family: PlatformGemini, Binding: "0a1b2c3d"}
	c := &Request{Model: "gemini-3-pro-preview", Msgs: []Message{
		{Role: RoleUser, Path: "messages[0]", Parts: []Part{textPart("go", "messages[0].content")}},
		{Role: RoleAssistant, Path: "messages[1]", Parts: []Part{
			{Kind: PartText, Path: "messages[1].content[0]", Text: "calling", Signature: "U0lHX1Q=", SignedBy: own},
			{Kind: PartToolCall, Path: "messages[1].content[1]", Call: &Call{ID: "t1", Name: "f", Kind: ToolFunction, Args: "{}"}, Signature: "U0lHX0M=", SignedBy: own}}},
		{Role: RoleTool, Path: "messages[2]", Parts: []Part{{Kind: PartToolResult, Path: "messages[2]",
			Result: &Result{ID: "t1", Parts: []Part{textPart("ok", "messages[2].content")}}}}},
	}}
	var l losses
	out, err := buildGeminiRequest(c, buildOpts{BuildOptions: BuildOptions{SignatureBinding: own.Binding}}, &l)
	if err != nil {
		t.Fatal(err)
	}
	got := jsonOf(t, out.(jobject)["contents"])
	if !strings.Contains(got, `{"text":"calling","thoughtSignature":"U0lHX1Q="},{"functionCall":{"args":{},"id":"t1","name":"f"},"thoughtSignature":"U0lHX0M="}`) ||
		strings.Contains(got, thoughtSignatureBypass) {
		t.Errorf("contents %s", got)
	}
}

// TestMediaTypeByExtension: audio and video Gemini takes are typed by
// extension too, from the fixed table rather than the host's MIME database,
// so a download served as octet-stream still goes inline.
func TestMediaTypeByExtension(t *testing.T) {
	for p, want := range map[string]string{"/a.PNG": "image/png", "/talk.mp3": "audio/mp3", "/clip.mp4": "video/mp4",
		"/x.webm": "video/webm", "/s.flac": "audio/flac", "/a.exe": "", "/noext": ""} {
		if got := MediaTypeByExtension(p); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
	var asked []string
	fetch := fakeFetch(map[string]string{"https://example.com/talk.mp3": "application/octet-stream;TVAz"}, &asked)
	out, lost := anthropicToGemini(t, `{"model":"gemini-2.5-flash","max_tokens":10,"messages":[{"role":"user","content":[
		{"type":"image","source":{"type":"url","url":"https://example.com/talk.mp3"}}]}]}`, Options{Fetch: fetch})
	if got := jsonOf(t, out["contents"]); !strings.Contains(got, `{"inlineData":{"data":"TVAz","mimeType":"audio/mp3"}}`) || len(lost) != 0 {
		t.Errorf("mp3: %s, losses %v", got, lost)
	}
}
