package irwire

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	"github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

func param(name, path string, v any) *canon.Param {
	return &canon.Param{Name: name, Path: path, Value: v}
}

func ptr[T any](v T) *T { return &v }

// fullRequest is a request with every field of the in-process form set
// somewhere, in the normal form the wire gives back (package doc).
func fullRequest() *canon.Request {
	png := joinDataURL("image/png", []byte{0x89, 'P', 'N', 'G', 0, 1, 2})
	pdf := joinDataURL("application/pdf", []byte("%PDF-1.7"))
	return &canon.Request{
		Platform:  canon.PlatformAnthropic,
		Protocol:  "anthropic.messages",
		Model:     "claude-sonnet-4-5",
		Stream:    true,
		Reply:     canon.ReplyOptions{IncludeUsage: true, LegacyFunctions: true, ReasoningUnrequested: true},
		MaxTokens: 4096,
		MaxPath:   "sampling.max_tokens",
		System: []canon.Part{
			{Kind: canon.PartText, Path: "system[0]", Text: "You are terse.",
				Cache: param("cache_control", "system[0].cache_control", map[string]any{"type": "ephemeral", "ttl": "1h"})},
		},
		Msgs: []canon.Message{
			{Role: canon.RoleDeveloper, Path: "messages[0]", Parts: []canon.Part{{Kind: canon.PartText, Path: "messages[0].content", Text: "Answer in French."}}},
			{Role: canon.RoleUser, Path: "messages[1]", Parts: []canon.Part{
				{Kind: canon.PartText, Path: "messages[1].content[0]", Text: "What is in these?",
					Cache: param("prompt_cache_breakpoint", "messages[1].content[0].prompt_cache_breakpoint", true)},
				{Kind: canon.PartImage, Path: "messages[1].content[1]", URL: png, Detail: param("detail", "messages[1].content[1].detail", "high")},
				{Kind: canon.PartImage, Path: "messages[1].content[2]", URL: "https://example.com/cat.png"},
				{Kind: canon.PartFile, Path: "messages[1].content[3]", Data: pdf, Filename: "paper.pdf"},
				{Kind: canon.PartFile, Path: "messages[1].content[4]", URL: "https://example.com/a.pdf", DeclaredType: "application/pdf"},
				{Kind: canon.PartFile, Path: "messages[1].content[5]", FileID: "file-123"},
				{Kind: canon.PartFile, Path: "messages[1].content[6]", Text: "plain text source", Filename: "notes.txt"},
			}},
			{Role: canon.RoleAssistant, Path: "messages[2]", UpstreamID: "msg_0a1b", Parts: []canon.Part{
				{Kind: canon.PartThinking, Path: "messages[2].content[0]", Text: "Let me look.", Signature: "c2lnLXRoaW5raW5n", SignedBy: canon.Signer{Family: "gemini", Binding: "acct-7"}, GTS1: "gts1.AAAA"},
				{Kind: canon.PartThinking, Path: "messages[2].content[1]", Sealed: json.RawMessage(`{"type":"redacted_thinking","data":"b3BhcXVl"}`), SealedBy: canon.PlatformAnthropic},
				{Kind: canon.PartText, Path: "messages[2].content[2]", Text: "A cat.", Signature: "c2lnLXRleHQ=", SigPath: "messages[2].content[2]"},
				{Kind: canon.PartRefusal, Path: "messages[2].content[3]", Text: "I cannot open the second file."},
				{Kind: canon.PartToolCall, Path: "messages[2].content[4]", Signature: "c2lnLWNhbGw=", SigPath: "messages[2].content[4]",
					Call: &canon.Call{ID: "call_1", Name: "get_weather", Kind: canon.ToolFunction, Args: `{"city":"Paris"}`}},
				{Kind: canon.PartToolCall, Path: "messages[2].content[5]", Call: &canon.Call{ID: "call_2", Name: "shell", Kind: canon.ToolCustom, Args: "ls -la"}},
			}},
			{Role: canon.RoleTool, Path: "messages[3]", Parts: []canon.Part{
				{Kind: canon.PartToolResult, Path: "messages[3].content[0]", Result: &canon.Result{ID: "call_1", IsError: true, ErrorPath: "messages[3].content[0]",
					Parts: []canon.Part{
						{Kind: canon.PartText, Path: "messages[3].content[0].content[0]", Text: "18C, cloudy"},
						{Kind: canon.PartImage, Path: "messages[3].content[0].content[1]", URL: png},
					}}},
			}},
			{Role: canon.RoleUser, Path: "messages[4]", Parts: []canon.Part{
				{Kind: canon.PartToolResult, Path: "messages[4].content[0]", Result: &canon.Result{Unanswering: true,
					Parts: []canon.Part{{Kind: canon.PartText, Path: "messages[4].content[0].content", Text: "orphan"}}}},
			}},
			{Role: canon.RoleSystem, Path: "messages[5]", Parts: []canon.Part{{Kind: canon.PartText, Path: "messages[5].content", Text: "Stay brief."}}},
			{Role: canon.RoleAssistant, Path: "messages[6]", Parts: []canon.Part{{Kind: canon.PartText, Path: "messages[6].content", Text: "Bien"}}},
		},
		Sampling: canon.Sampling{
			Temperature:       param(canon.ParamTemperature, "sampling.temperature", json.Number("0.5")),
			TopP:              param(canon.ParamTopP, "sampling.top_p", json.Number("0.95")),
			TopK:              param(canon.ParamTopK, "sampling.top_k", json.Number("40")),
			Stop:              param(canon.ParamStop, "sampling.stop", []any{"END", "\n\n"}),
			Seed:              param(canon.ParamSeed, "sampling.seed", json.Number("9007199254740993")),
			PresencePenalty:   param(canon.ParamPresencePenalty, "sampling.presence_penalty", json.Number("-0.25")),
			FrequencyPenalty:  param(canon.ParamFrequencyPenalty, "sampling.frequency_penalty", json.Number("1e-07")),
			ParallelToolCalls: param(canon.ParamParallelToolCalls, "sampling.parallel_tool_calls", false),
		},
		Service: canon.Service{
			Tier:             param(canon.ParamServiceTier, "service.tier", "priority"),
			CacheKey:         param(canon.ParamCacheKey, "service.cache_key", "tenant-42"),
			SafetyIdentifier: param(canon.ParamSafetyIdentifier, "service.safety_identifier", "user-1"),
		},
		Ext: []canon.Ext{
			{Platform: canon.PlatformAnthropic, Param: canon.Param{Name: "metadata", Path: "metadata", Value: map[string]any{"user_id": "u1", "n": json.Number("3")}}},
			{Platform: canon.PlatformAnthropic, Param: canon.Param{Name: "temperature", Path: "generationConfig.temperature", Value: json.Number("0.7")}},
		},
		Format: &canon.Format{Path: "response_format", Type: canon.FormatJSONSchema, Name: "answer", Description: "The answer.",
			Schema: map[string]any{"type": "object", "properties": map[string]any{"n": map[string]any{"type": "integer", "minimum": json.Number("0")}}}, Strict: ptr(true)},
		Reasoning:        &canon.Reasoning{Path: "thinking", Effort: "xhigh", Budget: 32000},
		ReasoningSummary: param(canon.ParamReasoningSummary, "reasoning.summary", "detailed"),
		ReasoningOff:     "thinking",
		Tools: []canon.Tool{
			{Path: "tools[0]", Kind: canon.ToolFunction, Name: "get_weather", Description: "Weather of a city.",
				Schema: map[string]any{"type": "object", "required": []any{"city"}},
				Details: []canon.Param{
					{Name: "strict", Path: "tools[0].strict", Value: true},
					{Name: "cache_control", Path: "tools[0].cache_control", Value: map[string]any{"type": "ephemeral"}},
					{Name: "defer_loading", Path: "tools[0].defer_loading", Value: true},
				}},
			{Path: "tools[1]", Kind: canon.ToolCustom, Name: "shell",
				Details: []canon.Param{{Name: "format", Path: "tools[1].format", Value: map[string]any{"type": "grammar", "syntax": "lark", "definition": "start: /.+/"}}}},
			{Path: "tools[2]", Kind: canon.ToolWebSearch,
				Details: []canon.Param{
					{Name: "search_context_size", Path: "tools[2].search_context_size", Value: "high"},
					{Name: "allowed_domains", Path: "tools[2].allowed_domains", Value: []any{"example.com"}},
					{Name: "blocked_domains", Path: "tools[2].blocked_domains", Value: []any{"spam.example"}},
					{Name: "max_uses", Path: "tools[2].max_uses", Value: json.Number("3")},
				},
				Location: map[string]any{"city": "Paris", "country": "FR", "region": "IDF", "timezone": "Europe/Paris"}},
		},
		Choice:     &canon.Choice{Path: "tool_choice", Mode: canon.ChoiceAllowed, Name: "get_weather", Allowed: []string{"get_weather", "shell"}, AllowedMode: canon.ChoiceRequired},
		LastIsTurn: true,
	}
}

// taskRequests are requests of the other tasks and of image output, with
// every field fullRequest does not set.
func taskRequests() []*canon.Request {
	png := joinDataURL("image/png", []byte{0x89, 'P', 'N', 'G', 3})
	return []*canon.Request{
		{Platform: canon.PlatformOpenAI, Protocol: "openai.embeddings", Model: "text-embedding-3-small", Task: canon.TaskEmbed,
			Embed: &canon.EmbedSpec{Dimensions: 256, TaskType: "RETRIEVAL_DOCUMENT", Titles: []string{"", "Cats"}, EncodingFormat: "base64"},
			Msgs: []canon.Message{
				{Role: canon.RoleUser, Path: "input[0]", Parts: []canon.Part{{Kind: canon.PartText, Path: "input[0]", Text: "dogs"}}},
				{Role: canon.RoleUser, Path: "input[1]", Parts: []canon.Part{{Kind: canon.PartText, Path: "input[1]", Text: "cats"}}},
			}},
		{Platform: canon.PlatformAnthropic, Protocol: "anthropic.count_tokens", Model: "claude-sonnet-4-5", Task: canon.TaskCount,
			Msgs: []canon.Message{{Role: canon.RoleUser, Path: "messages[0]", Parts: []canon.Part{{Kind: canon.PartText, Path: "messages[0].content", Text: "hi"}}}}},
		{Platform: canon.PlatformOpenAI, Protocol: "openai.images", Model: "gpt-image-1",
			Output: &canon.OutputSpec{Modalities: []string{"image"}, Image: &canon.ImageSpec{N: 1, Size: "1024x1536", AspectRatio: "2:3",
				Quality: "high", Background: "transparent", Format: "webp", Compression: 80, PartialImages: 2}},
			Msgs: []canon.Message{{Role: canon.RoleUser, Path: "prompt", Parts: []canon.Part{
				{Kind: canon.PartText, Path: "prompt", Text: "A cat in a hat."},
				{Kind: canon.PartImage, Path: "images[0]", URL: png},
				{Kind: canon.PartImage, Path: "mask", URL: png, ImageRole: canon.ImageMask},
			}}}},
	}
}

var fullEnvelope = Envelope{
	Version:       "1.0",
	UpstreamModel: "claude-sonnet-4-5-20250929",
	Losses: []canon.Loss{
		{Category: canon.LossTool, Path: "tools[3]"},
		{Category: canon.LossReasoning, Path: "messages[2].content[0]"},
		{Category: canon.LossImage, Path: "messages[1].content[1].detail"},
		{Category: canon.LossOther, Path: "metadata.x", Note: "no such member upstream"},
	},
}

// overWire sends a message through its bytes, as a plugin call does.
func overWire[M proto.Message](t *testing.T, m M) M {
	t.Helper()
	b, err := proto.Marshal(m)
	require.NoError(t, err)
	out := m.ProtoReflect().New().Interface().(M)
	require.NoError(t, proto.Unmarshal(b, out))
	return out
}

func TestRoundTripRequest(t *testing.T) {
	want := fullRequest()
	requireEveryFieldSet(t, append([]*canon.Request{want}, taskRequests()...))

	for _, c := range taskRequests() {
		got, env, err := DecodeRequest(overWire(t, EncodeRequest(c, Envelope{Version: Version})))
		require.NoError(t, err)
		require.Equal(t, c, got, c.Protocol)
		require.Equal(t, Envelope{Version: Version}, env)
	}

	w := overWire(t, EncodeRequest(want, fullEnvelope))
	got, env, err := DecodeRequest(w)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, fullEnvelope, env)

	// What the wire types is in its field, not in ext.
	require.Equal(t, 0.5, w.GetSampling().GetTemperature())
	require.Equal(t, int64(9007199254740993), w.GetSampling().GetSeed())
	require.Equal(t, []string{"metadata", "temperature"}, []string{w.GetExt()[0].GetKey(), w.GetExt()[1].GetKey()})
	require.True(t, w.GetTools()[0].GetStrict())
	require.Equal(t, "defer_loading", w.GetTools()[0].GetExt()[0].GetKey())
	require.Equal(t, irv1.CustomFormat_TYPE_GRAMMAR, w.GetTools()[1].GetCustomFormat().GetType())
	require.Equal(t, int32(3), w.GetTools()[2].GetWebSearch().GetMaxUses())
	require.Equal(t, "Paris", w.GetTools()[2].GetWebSearch().GetUserLocation().GetCity())
	img := w.GetMessages()[1].GetParts()[1].GetImage()
	require.Equal(t, "image/png", img.GetMediaType())
	require.Equal(t, []byte{0x89, 'P', 'N', 'G', 0, 1, 2}, img.GetData())
	require.Empty(t, img.GetUrl())
	require.True(t, proto.Equal(&irv1.Signer{Family: "gemini", Binding: "acct-7"}, w.GetMessages()[2].GetParts()[0].GetSignedBy()))
	require.Equal(t, "anthropic.messages", w.GetSrcProtocol())
}

func TestRoundTripEmptyRequest(t *testing.T) {
	want := &canon.Request{Model: "m"}
	w := overWire(t, EncodeRequest(want, Envelope{}))
	require.Equal(t, Version, w.GetIrVersion())
	require.Nil(t, w.GetSampling())
	require.Nil(t, w.GetReasoning())
	got, env, err := DecodeRequest(w)
	require.NoError(t, err)
	require.Equal(t, want, got)
	require.Equal(t, Envelope{Version: Version}, env)
}

// A request as a parser leaves it is not in the normal form: scalars keep
// the client's paths and spellings, and a value may be one its wire field
// cannot hold. Nothing is lost: the wire form of what comes back is the wire
// form that went out.
func TestRoundTripRequestAsParsed(t *testing.T) {
	c := fullRequest()
	c.MaxPath = "max_tokens"
	c.Sampling.Temperature = param(canon.ParamTemperature, "temperature", json.Number("0.50"))
	c.Sampling.TopK = param(canon.ParamTopK, "top_k", json.Number("40.5"))
	c.Sampling.Stop = param(canon.ParamStop, "stop", []any{})
	c.Sampling.ParallelToolCalls = param(canon.ParamParallelToolCalls, "parallel_tool_calls", "yes")
	c.Service.Tier = param(canon.ParamServiceTier, "service_tier", json.Number("1"))
	c.ReasoningSummary = param(canon.ParamReasoningSummary, "reasoning.summary", "verbose")
	c.Reasoning.Path, c.ReasoningOff = "reasoning", ""
	c.Reasoning.Effort = "High" // not a word the enum names
	c.Msgs[1].Parts[1].URL = "data:image/png;base64,not base64!"
	c.Msgs[1].Parts[1].Detail.Path = "messages[1].content[1].image_url.detail"
	c.Msgs[1].Parts[3].Data = "data:application/pdf;base64,JVBERi0xLjc" // no padding
	c.Msgs[2].Parts[2].SigPath = "messages[2].content[2].thoughtSignature"
	c.Tools[0].Details = append(c.Tools[0].Details, canon.Param{Name: "strict", Path: "tools[0].function.strict", Value: false})
	c.Tools[2].Details[3].Value = json.Number("2.5")
	c.Tools[2].Details[1].Value = []any{"a", json.Number("1")}

	w1 := overWire(t, EncodeRequest(c, fullEnvelope))
	back, env, err := DecodeRequest(w1)
	require.NoError(t, err)
	w2 := EncodeRequest(back, env)
	require.True(t, proto.Equal(w1, w2), "wire form changed:\n%v\n%v", w1, w2)

	// The values their fields cannot hold are ext under the param's name,
	// before the client's own ext, with the client's path.
	spilled := map[string]string{}
	for _, x := range w1.GetExt()[:6] {
		require.Equal(t, "anthropic", x.GetFamily())
		spilled[x.GetKey()] = x.GetSrc() + " " + string(x.GetRaw())
	}
	require.Equal(t, map[string]string{
		"top_k":               "top_k 40.5",
		"stop":                "stop []",
		"parallel_tool_calls": `parallel_tool_calls "yes"`,
		"service_tier":        "service_tier 1",
		"reasoning_summary":   `reasoning.summary "verbose"`,
		"reasoning_effort":    `reasoning "High"`,
	}, spilled)
	require.Equal(t, "High", back.Reasoning.Effort)
	for _, x := range back.Ext {
		require.NotEqual(t, extReasoningEffort, x.Name)
	}
	require.Nil(t, w1.GetSampling().TopK)
	require.Empty(t, back.Sampling.TopK)
	require.Equal(t, json.Number("40.5"), back.Ext[0].Value) // the effort went back to Reasoning
	require.Equal(t, json.Number("0.5"), back.Sampling.Temperature.Value)
	require.Equal(t, "sampling.temperature", back.Sampling.Temperature.Path)

	// Media that is not plain base64 stays a URL.
	require.Equal(t, c.Msgs[1].Parts[1].URL, w1.GetMessages()[1].GetParts()[1].GetImage().GetUrl())
	require.Equal(t, c.Msgs[1].Parts[3].Data, w1.GetMessages()[1].GetParts()[3].GetFile().GetDataUrl())
	require.Equal(t, c.Msgs[1].Parts[3].Data, back.Msgs[1].Parts[3].Data)

	// Tool details the wire has no room for are the tool's ext.
	keys := func(list []*irv1.Ext) (out []string) {
		for _, x := range list {
			out = append(out, x.GetKey()+"="+string(x.GetRaw()))
		}
		return out
	}
	require.Equal(t, []string{"defer_loading=true", "strict=false"}, keys(w1.GetTools()[0].GetExt()))
	require.Equal(t, []string{`allowed_domains=["a",1]`, "max_uses=2.5"}, keys(w1.GetTools()[2].GetExt()))
	require.Equal(t, "tools[0].function.strict", back.Tools[0].Details[3].Path)
}

func TestDecodeRequestRefusesWhatAConverterMustNotProduce(t *testing.T) {
	cases := map[string]func(w *irv1.Request){
		"messages[0] has no role":                func(w *irv1.Request) { w.Messages[0].Role = 0 },
		"messages[1].parts[0] has no kind":       func(w *irv1.Request) { w.Messages[1].Parts[0].Kind = nil },
		"system[0].cache.raw_json is not JSON":   func(w *irv1.Request) { w.System[0].Cache.RawJson = []byte("{") },
		"tools[0] has no kind":                   func(w *irv1.Request) { w.Tools[0].Kind = 0 },
		"tools[0].schema_json is not JSON":       func(w *irv1.Request) { w.Tools[0].SchemaJson = []byte("nope") },
		"tools[0].ext[0].raw is not JSON":        func(w *irv1.Request) { w.Tools[0].Ext[0].Raw = []byte("[1,") },
		"ext[0].raw holds more than one":         func(w *irv1.Request) { w.Ext[0].Raw = []byte("1 2") },
		"format has no type":                     func(w *irv1.Request) { w.Format.Type = 0 },
		"format.schema_json is not JSON":         func(w *irv1.Request) { w.Format.SchemaJson = []byte("x") },
		"tool_choice has no mode":                func(w *irv1.Request) { w.ToolChoice.Mode = 0 },
		"a tool call is a function or a custom":  func(w *irv1.Request) { w.Messages[2].Parts[4].GetToolCall().Kind = irv1.ToolKind_TOOL_KIND_WEB_SEARCH },
		"tool_result.parts[0] has no kind":       func(w *irv1.Request) { w.Messages[3].Parts[0].GetToolResult().Parts[0].Kind = nil },
		"messages[3].parts[0] has no kind this ": func(w *irv1.Request) { w.Messages[3].Parts[0].Kind = nil },
	}
	for want, breakIt := range cases {
		w := EncodeRequest(fullRequest(), fullEnvelope)
		breakIt(w)
		_, _, err := DecodeRequest(w)
		require.ErrorContains(t, err, want)
	}
}

// A plugin's parse may leave out what only the core's parsers know: the
// client's own cache value, paths.
func TestDecodeRequestFromAPlugin(t *testing.T) {
	w := &irv1.Request{
		SrcProtocol: "acme.chat",
		ClientModel: "acme-1",
		Messages: []*irv1.Message{{Role: irv1.Message_ROLE_USER, Parts: []*irv1.Part{
			{Kind: &irv1.Part_Text{Text: &irv1.Text{Text: "hi"}}, Cache: &irv1.CacheMark{Type: irv1.CacheMark_TYPE_EPHEMERAL, Ttl: "5m"}},
			{Kind: &irv1.Part_Image{Image: &irv1.Image{Url: "https://example.com/a.png", Detail: "low"}}},
		}}},
		Tools:      []*irv1.Tool{{Kind: irv1.ToolKind_TOOL_KIND_CUSTOM, Name: "sh", CustomFormat: &irv1.CustomFormat{Type: irv1.CustomFormat_TYPE_TEXT}}},
		Sampling:   &irv1.Sampling{MaxTokens: ptr(int64(100))},
		Reasoning:  &irv1.Reasoning{Off: ptr(true)},
		ToolChoice: &irv1.ToolChoice{Mode: irv1.ToolChoice_MODE_NONE},
		Format:     &irv1.Format{Type: irv1.Format_TYPE_JSON_OBJECT},
		Ext:        []*irv1.Ext{{Family: "plugin:_acme__codec", Key: "mood", Raw: []byte(`"calm"`)}},
		Losses: []*irv1.Loss{{Category: irv1.Loss_Category(99), Path: "x", Hop: "parse"},
			{Category: irv1.Loss_CATEGORY_TOOL, Path: "y", Hop: "parse", Note: "why"}, {Category: irv1.Loss_CATEGORY_TOOL, Path: "z", Note: "why"}},
	}
	c, env, err := DecodeRequest(w)
	require.NoError(t, err)
	// The platform of a plugin's protocol is for the caller to set.
	require.Empty(t, c.Platform)
	require.Equal(t, "acme.chat", c.Protocol)
	require.Equal(t, param("cache_control", "cache_control", map[string]any{"type": "ephemeral", "ttl": "5m"}), c.Msgs[0].Parts[0].Cache)
	require.Equal(t, param("detail", "detail", "low"), c.Msgs[0].Parts[1].Detail)
	require.Equal(t, []canon.Param{{Name: "format", Path: "format", Value: map[string]any{"type": "text"}}}, c.Tools[0].Details)
	require.Equal(t, "sampling.max_tokens", c.MaxPath)
	require.Equal(t, "reasoning", c.ReasoningOff)
	require.Nil(t, c.Reasoning)
	require.Equal(t, "tool_choice", c.Choice.Path)
	require.Equal(t, "format", c.Format.Path)
	require.Equal(t, canon.Ext{Platform: "plugin:_acme__codec", Param: canon.Param{Name: "mood", Path: "mood", Value: "calm"}}, c.Ext[0])
	require.Equal(t, []canon.Loss{{Category: canon.LossOther, Path: "x", Note: "parse"},
		{Category: canon.LossTool, Path: "y", Note: "parse: why"}, {Category: canon.LossTool, Path: "z", Note: "why"}}, env.Losses)
}

// ---------------------------------------------------------------- replies

// fullStream is a reply with every delta and every field of a block set
// somewhere.
func fullStream() []canon.Delta {
	return []canon.Delta{
		{Op: canon.DeltaStart, Start: &canon.Msg{ID: "msg_1", Model: "gemini-2.5-pro", Created: 1764800000}},
		{Op: canon.DeltaUsage, Usage: &canon.Usage{Set: true, Input: 120}},
		{Op: canon.DeltaBlockStart, Index: 0, Block: &canon.Block{Kind: canon.BlockReasoning, Src: "content[0]"}},
		{Op: canon.DeltaReasoning, Index: 0, Text: "Thinking about "},
		{Op: canon.DeltaReasoning, Index: 0, Text: "cats."},
		{Op: canon.DeltaReasoningState, Index: 0, Text: "c2lnMQ==", SignedBy: canon.Signer{Family: "gemini", Binding: "acct-7"}, GTS1: "gts1.token-1"},
		{Op: canon.DeltaSealed, Index: 0, Sealed: json.RawMessage(`{"type":"reasoning","encrypted_content":"eA=="}`), SealedBy: canon.PlatformOpenAI},
		{Op: canon.DeltaBlockStop, Index: 0},
		{Op: canon.DeltaBlockStart, Index: 1, Block: &canon.Block{Kind: canon.BlockText, Src: "content[1]"}},
		{Op: canon.DeltaText, Index: 1, Text: "Cats purr [1]."},
		{Op: canon.DeltaCitation, Index: 1, Cite: &canon.Citation{URL: "https://example.com/cats", Title: "Cats", Start: 10, End: 13}},
		{Op: canon.DeltaBlockStop, Index: 1},
		{Op: canon.DeltaBlockStart, Index: 2, Block: &canon.Block{Kind: canon.BlockToolCall, ToolID: "call_1", ToolName: "get_weather", ToolKind: canon.ToolFunction, Signature: "c2lnMg==", SignedBy: canon.Signer{Family: "gemini", Binding: "acct-7"}, GTS1: "call_1.gts1.token-2", Src: "content[2]"}},
		{Op: canon.DeltaArgs, Index: 2, Text: `{"city":`},
		{Op: canon.DeltaArgs, Index: 2, Text: `"Paris"}`},
		{Op: canon.DeltaBlockStop, Index: 2},
		{Op: canon.DeltaBlockStart, Index: 3, Block: &canon.Block{Kind: canon.BlockToolCall, ToolID: "call_2", ToolName: "shell", ToolKind: canon.ToolCustom}},
		{Op: canon.DeltaArgs, Index: 3, Text: "ls"},
		{Op: canon.DeltaBlockStop, Index: 3},
		{Op: canon.DeltaBlockStart, Index: 4, Block: &canon.Block{Kind: canon.BlockRefusal}},
		{Op: canon.DeltaText, Index: 4, Text: "No more."},
		{Op: canon.DeltaBlockStop, Index: 4},
		{Op: canon.DeltaBlockStart, Index: 5, Block: &canon.Block{Kind: canon.BlockImage, MIME: "image/png", Data: "iVBORwABAg==", Revised: "A purring cat.", Src: "content[5]"}},
		{Op: canon.DeltaBlockStop, Index: 5},
		{Op: canon.DeltaBlockStart, Index: 6, Block: &canon.Block{Kind: canon.BlockOpaque, Raw: json.RawMessage(`{"type":"server_tool_use","id":"srv_1"}`), Src: "content[6]"}},
		{Op: canon.DeltaBlockStop, Index: 6},
		{Op: canon.DeltaBlockStart, Index: 7, Block: &canon.Block{Kind: canon.BlockEmbedding, Vector: []float32{0.25, -1.5, 3e-8}, Src: "data[0]"}},
		{Op: canon.DeltaBlockStop, Index: 7},
		{Op: canon.DeltaReasoningState, Index: 0, Text: "c2lnMy1sYXRl", SignedBy: canon.Signer{Family: "gemini", Binding: "acct-7"}, GTS1: "gts1.token-3"},
		{Op: canon.DeltaUsage, Usage: &canon.Usage{Set: true, Input: 120, CacheRead: 40, CacheWrite5m: 10, CacheWrite1h: 5, Output: 60, Reasoning: 20}},
		{Op: canon.DeltaFinish, Finish: &canon.Finish{Reason: canon.FinishToolUse, Anthropic: "tool_use", Raw: "STOP", StopSequence: "END"}},
	}
}

// counted is the reply to a count request.
func counted() []canon.Delta {
	return []canon.Delta{
		{Op: canon.DeltaStart, Start: &canon.Msg{Model: "claude-sonnet-4-5"}},
		{Op: canon.DeltaUsage, Usage: &canon.Usage{Set: true, Input: 42, CountOnly: true}},
		{Op: canon.DeltaFinish, Finish: &canon.Finish{}},
	}
}

func decodeAll(t *testing.T, evs []*irv1.Event) []canon.Delta {
	t.Helper()
	ds, err := new(Decoder).Decode(overWire(t, &irv1.EventBatch{Events: evs}).GetEvents())
	require.NoError(t, err)
	return ds
}

func TestRoundTripStream(t *testing.T) {
	want := fullStream()
	failed := []canon.Delta{
		{Op: canon.DeltaStart, Start: &canon.Msg{}},
		{Op: canon.DeltaError, Err: &canon.UpstreamError{Status: 529, Type: "overloaded_error", Code: "server_is_overloaded", Message: "Overloaded", Retryable: true, RetryAfter: 1500 * time.Millisecond}},
	}
	// A streamed block starts without content and a start names no blocks:
	// those fields belong to a complete reply (TestRoundTripMsg).
	requireEveryFieldSet(t, append(append(want, failed...), counted()...), "Block.Text", "Block.Args", "Block.Annotations", "Block.Sealed", "Block.SealedBy", "Msg.Blocks", "Msg.Finish", "Msg.Usage")
	require.Equal(t, counted(), decodeAll(t, new(Encoder).Encode(counted())))

	enc := &Encoder{}
	evs := enc.Encode(want)
	for i, ev := range evs {
		require.Equal(t, uint64(i+1), ev.GetSeq())
	}
	require.Equal(t, want, decodeAll(t, evs))
	require.Equal(t, failed, decodeAll(t, new(Encoder).Encode(failed)))

	// However the events are cut into batches, the deltas are the same.
	dec := new(Decoder)
	var got []canon.Delta
	for _, ev := range evs {
		ds, err := dec.Decode([]*irv1.Event{ev})
		require.NoError(t, err)
		got = append(got, ds...)
	}
	require.Equal(t, want, got)

	// The signers are the upstream's family and the account's binding; an
	// image's bytes travel as bytes.
	require.True(t, proto.Equal(&irv1.Signer{Family: "gemini", Binding: "acct-7"}, evs[5].GetSignature().GetSignedBy()))
	// The token the core made for a signature travels with it.
	require.Equal(t, "gts1.token-1", evs[5].GetSignature().GetClientToken())
	require.Equal(t, "call_1.gts1.token-2", evs[12].GetBlockStart().GetClientToken())
	var image *irv1.ImageData
	for _, ev := range evs {
		if ev.GetImageData() != nil {
			image = ev.GetImageData()
		}
	}
	require.Equal(t, []byte{0x89, 'P', 'N', 'G', 0, 1, 2}, image.GetData())
	require.True(t, image.GetFinal())
}

// fold builds the complete reply of a stream, as a writer of a non-stream
// answer does.
func fold(t *testing.T, ds []canon.Delta) *canon.Msg {
	t.Helper()
	m := &canon.Msg{}
	for _, d := range ds {
		switch d.Op {
		case canon.DeltaStart:
			m.ID, m.Model, m.Created = d.Start.ID, d.Start.Model, d.Start.Created
		case canon.DeltaBlockStart:
			require.Len(t, m.Blocks, d.Index)
			m.Blocks = append(m.Blocks, *d.Block)
		case canon.DeltaText, canon.DeltaReasoning:
			m.Blocks[d.Index].Text += d.Text
		case canon.DeltaArgs:
			m.Blocks[d.Index].Args += d.Text
		case canon.DeltaReasoningState:
			m.Blocks[d.Index].Signature, m.Blocks[d.Index].SignedBy, m.Blocks[d.Index].GTS1 = d.Text, d.SignedBy, d.GTS1
		case canon.DeltaSealed:
			m.Blocks[d.Index].Sealed, m.Blocks[d.Index].SealedBy = d.Sealed, d.SealedBy
		case canon.DeltaCitation:
			m.Blocks[d.Index].Annotations = append(m.Blocks[d.Index].Annotations, *d.Cite)
		case canon.DeltaUsage:
			m.Usage = *d.Usage
		case canon.DeltaFinish:
			m.Finish = *d.Finish
		}
	}
	return m
}

func TestRoundTripMsg(t *testing.T) {
	want := fold(t, fullStream())
	count := fold(t, counted())
	requireEveryFieldSet(t, []*canon.Msg{want, count})
	evs := new(Encoder).Msg(want)
	require.Equal(t, want, fold(t, decodeAll(t, evs)))
	require.Equal(t, count, fold(t, decodeAll(t, new(Encoder).Msg(count))))
	require.NotNil(t, evs[len(evs)-1].GetFinish())

	// A reply without usage says nothing about usage.
	bare := &canon.Msg{ID: "m", Blocks: []canon.Block{{Kind: canon.BlockText, Text: "hi"}}}
	require.Equal(t, bare, fold(t, decodeAll(t, new(Encoder).Msg(bare))))
}

func TestDecoderReadsWhatAPluginReaderSends(t *testing.T) {
	seq := uint64(0)
	ev := func(e *irv1.Event) *irv1.Event { seq++; e.Seq = seq; return e }
	evs := []*irv1.Event{
		ev(&irv1.Event{Kind: &irv1.Event_Start{Start: &irv1.Start{Id: "r1", UsageIn: &irv1.Usage{InputTokens: 9}}}}),
		ev(&irv1.Event{Kind: &irv1.Event_Alive{Alive: &irv1.Alive{}}}),
		ev(&irv1.Event{Kind: &irv1.Event_Facts{Facts: &irv1.Facts{ServedModel: "x"}}}),
		ev(&irv1.Event{Kind: &irv1.Event_Search{Search: &irv1.Search{Query: "cats"}}}),
		// An image in three pieces, the media type on the first.
		ev(&irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: 0, Type: irv1.BlockStart_TYPE_IMAGE}}}),
		ev(&irv1.Event{Kind: &irv1.Event_ImageData{ImageData: &irv1.ImageData{Index: 0, MediaType: "image/png", Data: []byte{1, 2}}}}),
		ev(&irv1.Event{Kind: &irv1.Event_ImageData{ImageData: &irv1.ImageData{Index: 0, Data: []byte{3}}}}),
		ev(&irv1.Event{Kind: &irv1.Event_ImageData{ImageData: &irv1.ImageData{Index: 0, Data: []byte{4, 5}, Final: true}}}),
		ev(&irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: 0}}}),
		// An image the reader never marked final ends with its block.
		ev(&irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: 1, Type: irv1.BlockStart_TYPE_IMAGE}}}),
		ev(&irv1.Event{Kind: &irv1.Event_ImageData{ImageData: &irv1.ImageData{Index: 1, MediaType: "image/webp", Data: []byte{7}}}}),
		ev(&irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: 1}}}),
		// A block this version has no kind for is opaque.
		ev(&irv1.Event{Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Index: 2, Type: irv1.BlockStart_TYPE_SEARCH, Src: "out[2]"}}}),
		ev(&irv1.Event{Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{Index: 2}}}),
		// An event of a newer version.
		ev(&irv1.Event{}),
		ev(&irv1.Event{Kind: &irv1.Event_Finish{Finish: &irv1.Finish{Reason: irv1.Finish_REASON_STOP}}}),
	}
	require.Equal(t, []canon.Delta{
		{Op: canon.DeltaStart, Start: &canon.Msg{ID: "r1"}},
		{Op: canon.DeltaUsage, Usage: &canon.Usage{Set: true, Input: 9}},
		{Op: canon.DeltaBlockStart, Index: 0, Block: &canon.Block{Kind: canon.BlockImage, MIME: "image/png", Data: "AQIDBAU="}},
		{Op: canon.DeltaBlockStop, Index: 0},
		{Op: canon.DeltaBlockStart, Index: 1, Block: &canon.Block{Kind: canon.BlockImage, MIME: "image/webp", Data: "Bw=="}},
		{Op: canon.DeltaBlockStop, Index: 1},
		{Op: canon.DeltaBlockStart, Index: 2, Block: &canon.Block{Kind: canon.BlockOpaque, Src: "out[2]"}},
		{Op: canon.DeltaBlockStop, Index: 2},
		{Op: canon.DeltaFinish, Finish: &canon.Finish{Reason: canon.FinishStop}},
	}, decodeAll(t, evs))
}

func TestDecoderRefusesBrokenStreams(t *testing.T) {
	start := &irv1.Event{Seq: 1, Kind: &irv1.Event_Start{Start: &irv1.Start{}}}
	cases := map[string][]*irv1.Event{
		"event 2 follows event 0":                    {{Seq: 2, Kind: &irv1.Event_Start{Start: &irv1.Start{}}}},
		"event 3 follows event 1":                    {start, {Seq: 3, Kind: &irv1.Event_BlockStop{BlockStop: &irv1.BlockStop{}}}},
		"event 1 follows event 1":                    {start, start},
		"image data for block 4":                     {start, {Seq: 2, Kind: &irv1.Event_ImageData{ImageData: &irv1.ImageData{Index: 4}}}},
		"finish has no reason":                       {start, {Seq: 2, Kind: &irv1.Event_Finish{Finish: &irv1.Finish{}}}},
		"a tool call is a function or a custom call": {start, {Seq: 2, Kind: &irv1.Event_BlockStart{BlockStart: &irv1.BlockStart{Type: irv1.BlockStart_TYPE_TOOL_CALL}}}},
	}
	for want, evs := range cases {
		_, err := new(Decoder).Decode(evs)
		require.ErrorContains(t, err, want)
	}
}

// ---------------------------------------------------------------- coverage

// requireEveryFieldSet fails when a field of a struct type reachable from v
// is the zero value everywhere in v: a round trip of v then says nothing
// about that field. A field added to the in-process form fails here until a
// fixture sets it, and the round trip fails until the mapping carries it.
func requireEveryFieldSet(t *testing.T, v any, except ...string) {
	t.Helper()
	set, all := map[string]bool{}, map[string]bool{}
	types(reflect.TypeOf(v), all, map[reflect.Type]bool{})
	mark(reflect.ValueOf(v), set)
	for _, field := range except {
		require.False(t, set[field], "%s is set: it is not an exception", field)
		delete(all, field)
	}
	for field := range all {
		if !set[field] {
			t.Errorf("no fixture value sets %s", field)
		}
	}
}

// types lists the fields of the struct types reachable from t.
func types(t reflect.Type, all map[string]bool, seen map[reflect.Type]bool) {
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Map:
		types(t.Elem(), all, seen)
	case reflect.Struct:
		if seen[t] {
			return
		}
		seen[t] = true
		for i := range t.NumField() {
			if !t.Field(i).IsExported() { // a build's own notes: they do not travel
				continue
			}
			all[t.Name()+"."+t.Field(i).Name] = true
			types(t.Field(i).Type, all, seen)
		}
	}
}

// mark records the fields that are not zero somewhere in v.
func mark(v reflect.Value, set map[string]bool) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			mark(v.Elem(), set)
		}
	case reflect.Slice:
		for i := range v.Len() {
			mark(v.Index(i), set)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if !v.Field(i).IsZero() {
				set[v.Type().Name()+"."+v.Type().Field(i).Name] = true
			}
			mark(v.Field(i), set)
		}
	}
}

// An effort the enum does not name is all the request says about reasoning:
// it still comes back.
func TestRoundTripUnnamedEffortAlone(t *testing.T) {
	c := &canon.Request{Platform: canon.PlatformOpenAI, Protocol: "openai.chat", Model: "m",
		Reasoning: &canon.Reasoning{Path: "reasoning_effort", Effort: "ultra"}}
	w := overWire(t, EncodeRequest(c, Envelope{Version: Version}))
	require.Equal(t, irv1.Reasoning_EFFORT_UNSPECIFIED, w.GetReasoning().GetEffort())
	back, _, err := DecodeRequest(w)
	require.NoError(t, err)
	require.Equal(t, c.Reasoning, back.Reasoning)
	require.Empty(t, back.Ext)
}

// The label of an error on the wire follows the status it stands for; a
// reply that only ended without an answer is no upstream error, and an
// account's code is the credential's whatever the type says.
func TestErrorClass(t *testing.T) {
	for name, tc := range map[string]struct {
		err  canon.UpstreamError
		want irv1.Error_Class
	}{
		"status":            {canon.UpstreamError{Status: 429}, irv1.Error_CLASS_RATE_LIMIT},
		"type":              {canon.UpstreamError{Type: "invalid_request_error"}, irv1.Error_CLASS_INVALID_REQUEST},
		"overloaded":        {canon.UpstreamError{Type: "overloaded_error"}, irv1.Error_CLASS_OVERLOADED},
		"google":            {canon.UpstreamError{Type: "FAILED_PRECONDITION"}, irv1.Error_CLASS_INVALID_REQUEST},
		"account code":      {canon.UpstreamError{Type: "invalid_request_error", Code: "account_deactivated"}, irv1.Error_CLASS_AUTH},
		"cut stream":        {canon.UpstreamError{Message: "upstream stream ended unexpectedly", Retryable: true}, irv1.Error_CLASS_EMPTY_REPLY},
		"retryable, status": {canon.UpstreamError{Status: 503, Retryable: true}, irv1.Error_CLASS_UPSTREAM},
		"unknown":           {canon.UpstreamError{Type: "whatever"}, irv1.Error_CLASS_UPSTREAM},
	} {
		require.Equal(t, tc.want, ErrorClass(&tc.err), name)
		require.Equal(t, tc.want, encodeError(&tc.err).GetClass(), name)
	}
}

func TestRoundTripAnthropicSpeedFast(t *testing.T) {
	inSide, ok := canon.Builtin(canon.ProtocolAnthropic)
	require.True(t, ok)
	for _, body := range []string{
		`{"model":"claude-opus-4-6","max_tokens":32,"speed":"fast","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"claude-opus-4-6","max_tokens":32,"service_tier":"standard_only","speed":"fast","messages":[{"role":"user","content":"hi"}]}`,
		`{"model":"claude-opus-4-6","max_tokens":32,"speed":"fast","service_tier":"auto","messages":[{"role":"user","content":"hi"}]}`,
	} {
		parsed, lost, err := inSide.Inbound.Parse(t.Context(), canon.ParseInput{Body: []byte(body)})
		require.NoError(t, err)
		require.Empty(t, lost)
		require.NotNil(t, parsed.Service.Tier)
		require.Equal(t, "priority", parsed.Service.Tier.Value)
		require.Empty(t, parsed.Ext)

		w := overWire(t, EncodeRequest(parsed, Envelope{Version: Version}))
		require.Equal(t, "priority", w.GetService().GetTier())
		require.Empty(t, w.GetExt())

		decoded, _, err := DecodeRequest(w)
		require.NoError(t, err)
		require.NotNil(t, decoded.Service.Tier)
		require.Equal(t, "priority", decoded.Service.Tier.Value)
		require.Equal(t, canon.ParamServiceTier, decoded.Service.Tier.Name)
	}
}
