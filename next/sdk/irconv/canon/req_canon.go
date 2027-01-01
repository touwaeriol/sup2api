package canon

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// The request conversions between OpenAI chat, OpenAI responses and
// Anthropic messages (CONVERT-MATRIX §9) share one protocol-neutral request
// form: a parser per client protocol reads the body into a Request, a
// builder per upstream protocol writes it out. Every element keeps its
// client path, so whichever side cannot express it records the Loss there.
//
//   - A parser only reads: it maps what the request form can hold, records
//     a Loss for what it cannot (unknown members, hosted tools, ...), and
//     fails with RequestError when the request cannot be expressed at all.
//     Reasoning history is read too (partThinking); what becomes of it is
//     not the parser's to decide.
//   - leaveOut then takes out what no built-in builder writes yet, at the
//     client's path.
//   - A builder takes what its protocol expresses. Scalar parameters are
//     recorded with param: the ones of IR v1 in the typed fields of
//     Request (sampling, service, reasoningSummary), the rest in ext
//     under the client's platform. A builder takes the ones it knows and
//     every param left over is an "other" loss.
//
// The form follows IR v1 (the Request of sub2api.ir.v1): what the wire
// format types, this form names.

// Request is a client request in the protocol-neutral form.
type Request struct {
	// platform is the platform of the client protocol (platformOpenAI,
	// ...), set by the parser: the family of ext and of the signatures and
	// sealed reasoning the client sent back.
	Platform string
	// protocol is the client protocol, e.g. "anthropic.messages"
	// (Inbound.Parse sets it: two protocols may share a parser).
	Protocol string
	Model    string
	Stream   bool
	// maxTokens is the client's output limit (0: none) given at maxPath.
	MaxTokens int64
	MaxPath   string
	// system is the system prompt outside the conversation (Anthropic
	// system, Responses instructions); system and developer messages in the
	// conversation stay in msgs.
	System   []Part
	Msgs     []Message
	Sampling Sampling
	Service  Service
	// ext are the scalar members IR v1 does not type, as the client gave
	// them, each under the client's platform.
	Ext       []Ext
	Format    *Format
	Reasoning *Reasoning
	// reasoningSummary is the reasoning summary the client asked to see
	// (auto, concise, detailed), with or without an effort.
	ReasoningSummary *Param
	// reasoningOff is the path where the client explicitly turned reasoning
	// off (Anthropic thinking.type disabled) without asking for an effort;
	// only a builder that can switch thinking off (Gemini) reads it.
	ReasoningOff string
	Tools        []Tool
	Choice       *Choice
	// leftMedia are the media types of the parts the form cannot hold
	// (audio, video, a file only the client's own upstream knows). They
	// are losses of the parse, and still count for an estimate of the
	// request's tokens (Counted).
	leftMedia []string
	// LastIsTurn says a conversation ending with an assistant message ends
	// with a finished turn (OpenAI), not with the start of the reply for
	// the model to continue (a prefill: Anthropic, Gemini). The parser
	// sets it.
	LastIsTurn bool
	// Reply is what the client's reply depends on in its request; the
	// writer of the client's protocol reads it (WriteOpen.Request).
	Reply ReplyOptions
	// Task is what the request asks for: a reply (the zero value), the
	// embeddings of its inputs, or the count of its tokens.
	Task Task
	// Embed are the options of an embedding request (TaskEmbed); its
	// inputs are its user messages, one text part each.
	Embed *EmbedSpec
	// Output is the output the client asked for beyond text (an image
	// request): nil asks for text.
	Output *OutputSpec
	// customTools is a build's note for the reader of its reply
	// (Built): the custom tools that went upstream wrapped as functions.
	customTools map[string]bool
}

// Task is what a Request asks for (IR v1.1 Request.task).
type Task uint8

const (
	// TaskGenerate asks for a reply: a conversation, an image.
	TaskGenerate Task = iota
	// TaskEmbed asks for the embedding of each input.
	TaskEmbed
	// TaskCount asks how many input tokens the request would take; the
	// reply is Usage.Input with CountOnly.
	TaskCount
)

// String is generate, embed or count.
func (t Task) String() string {
	switch t {
	case TaskGenerate:
		return "generate"
	case TaskEmbed:
		return "embed"
	case TaskCount:
		return "count"
	}
	return fmt.Sprintf("task(%d)", uint8(t))
}

// EmbedSpec are the options of an embedding request, each zero when the
// client gave none.
type EmbedSpec struct {
	// Dimensions is the size of the vectors asked for (OpenAI dimensions,
	// Gemini outputDimensionality).
	Dimensions int64
	// TaskType is what the embeddings are for (Gemini taskType).
	TaskType string
	// Titles are the titles of the inputs, by input (Gemini title); empty
	// for an input without one.
	Titles []string
	// EncodingFormat is how the client wants the vectors written (OpenAI
	// float or base64): the client's writer applies it.
	EncodingFormat string
	// paths are where the client gave the options (req_embed.go).
	paths embedPaths
}

// OutputSpec is the output a request asks for beyond text.
type OutputSpec struct {
	// Modalities are the kinds of output asked for ("text", "image").
	Modalities []string
	// Image are the options of the images asked for.
	Image *ImageSpec
}

// ImageSpec are the options of a generated image, each zero when the client
// gave none.
type ImageSpec struct {
	// N is how many images.
	N int64
	// Size is "<width>x<height>" or a word (auto); AspectRatio a ratio
	// ("16:9").
	Size, AspectRatio   string
	Quality, Background string
	// Format is the image's file format (png, jpeg, webp); Compression its
	// compression level in percent.
	Format      string
	Compression int64
	// PartialImages is how many partial images to stream.
	PartialImages int64
	// paths are where the client gave the options, by the names of
	// imagePath (req_images.go).
	paths map[string]string
}

// Capabilities a side of a protocol needs of the other or offers it
// (Protocol.Needs, Protocol.Offers).
const (
	// CapImageOutput: the side produces images in its replies.
	CapImageOutput = "image_output"
)

// ReplyOptions are the members of a client request that shape its reply.
type ReplyOptions struct {
	// IncludeUsage: a chat client asked for stream_options.include_usage.
	IncludeUsage bool
	// LegacyFunctions: a chat client used functions/function_call, so the
	// reply carries message.function_call instead of tool_calls.
	LegacyFunctions bool
	// ReasoningUnrequested: the client gave an effort without asking to see
	// the reasoning, so a builder whose upstream shows it only on request
	// does not request it. The effort holds all the same.
	ReasoningUnrequested bool
}

// Param is a scalar request member under its neutral name (the OpenAI
// one where both exist), with the client path it came from.
type Param struct {
	Name, Path string
	Value      any
	taken      bool
}

// Sampling are the sampling parameters of IR v1, each nil when the
// client gave none. Values stay as decoded (json.Number, bool, a list of
// strings for stop), so a builder writes a number as the client wrote it.
type Sampling struct {
	Temperature, TopP, TopK           *Param
	Stop, Seed                        *Param
	PresencePenalty, FrequencyPenalty *Param
	ParallelToolCalls                 *Param
}

// Service are the service parameters of IR v1.
type Service struct {
	Tier, CacheKey, SafetyIdentifier *Param
}

// Ext is a member outside IR v1, kept under the platform whose client
// sent it. Its name is the client's member name.
type Ext struct {
	Platform string
	Param
}

// typedParams are the names of the params with a field of their own.
var typedParams = []string{ParamTemperature, ParamTopP, ParamTopK, ParamStop, ParamSeed, ParamPresencePenalty, ParamFrequencyPenalty,
	ParamParallelToolCalls, ParamServiceTier, ParamCacheKey, ParamSafetyIdentifier, ParamReasoningSummary}

// typed returns the field of the param called name, nil for an ext.
func (c *Request) typed(name string) **Param {
	switch name {
	case "temperature":
		return &c.Sampling.Temperature
	case "top_p":
		return &c.Sampling.TopP
	case "top_k":
		return &c.Sampling.TopK
	case "stop":
		return &c.Sampling.Stop
	case "seed":
		return &c.Sampling.Seed
	case "presence_penalty":
		return &c.Sampling.PresencePenalty
	case "frequency_penalty":
		return &c.Sampling.FrequencyPenalty
	case "parallel_tool_calls":
		return &c.Sampling.ParallelToolCalls
	case "service_tier":
		return &c.Service.Tier
	case "prompt_cache_key":
		return &c.Service.CacheKey
	case "safety_identifier":
		return &c.Service.SafetyIdentifier
	case "reasoning_summary":
		return &c.ReasoningSummary
	}
	return nil
}

// param records a scalar member for the builders under its neutral name: in
// its typed field, or in ext when it has none or the client gave it twice.
func (c *Request) param(name, path string, v any) {
	p := Param{Name: name, Path: path, Value: v}
	if f := c.typed(name); f != nil && *f == nil {
		*f = &p
		return
	}
	c.Ext = append(c.Ext, Ext{Platform: c.Platform, Param: p})
}

// take hands a param to the builder that expresses it.
func (c *Request) take(name string) (Param, bool) {
	if f := c.typed(name); f != nil && *f != nil && !(*f).taken {
		(*f).taken = true
		return **f, true
	}
	for i := range c.Ext {
		if p := &c.Ext[i].Param; p.Name == name && !p.taken {
			p.taken = true
			return *p, true
		}
	}
	return Param{}, false
}

// takeDisplay takes the client's thinking display (omitted, summarized) when
// the built request honors it: asked says whether the request asks the
// upstream to show the thinking.
func (c *Request) takeDisplay(asked bool) {
	if asked || c.Reply.ReasoningUnrequested {
		c.take("thinking_display")
	}
}

// SetSessionCacheKey makes the gateway's session value (what the matched
// sticky rule took from the request) the request's cache key, unless the
// client gave one. The builder of each protocol writes it as that protocol
// takes it; one with no such member leaves it out, which is no loss: the
// client did not send it.
func (c *Request) SetSessionCacheKey(v string) {
	if v != "" && c.Service.CacheKey == nil {
		c.Service.CacheKey = &Param{Name: ParamCacheKey, Value: v}
	}
}

// dropUntaken records every param no builder took as an "other" loss, but
// one without a client path (SetSessionCacheKey).
func (c *Request) dropUntaken(l *losses) {
	for _, name := range typedParams {
		if p := *c.typed(name); p != nil && !p.taken && p.Path != "" {
			l.add(LossOther, p.Path)
		}
	}
	for _, e := range c.Ext {
		if !e.taken {
			l.add(LossOther, e.Path)
		}
	}
}

// lastIsTurn reports a conversation that ends with an assistant message the
// client means as a finished turn (OpenAI), not as the start of the reply
// for the model to continue (a prefill: Anthropic, Gemini).
func (c *Request) lastIsTurn() bool {
	n := len(c.Msgs)
	return n > 0 && c.Msgs[n-1].Role == RoleAssistant && c.LastIsTurn
}

// Message roles of a Message. System and developer keep the client's
// name; a roleTool message holds exactly one tool result part.
const (
	RoleSystem    = "system"
	RoleDeveloper = "developer"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Message is one conversation message.
type Message struct {
	Role  string
	Path  string
	Parts []Part
	// UpstreamID is the upstream's id of the message (a Responses item
	// id): opaque, only for an upstream of the same platform. No built-in
	// parser sets it yet; the wire format carries it.
	UpstreamID string
}

func (m Message) isSystem() bool { return m.Role == RoleSystem || m.Role == RoleDeveloper }

// partKind is the kind of a Part.
type PartKind uint8

const (
	PartText PartKind = iota
	PartRefusal
	PartImage
	PartFile
	PartToolCall
	PartToolResult
	// partThinking is reasoning history: the text the model showed (text),
	// its signature (signature) or reasoning only its upstream can read
	// (sealed), any of them alone.
	PartThinking
)

// Part is one content part of a message. Only the fields of its kind
// are set.
type Part struct {
	Kind PartKind
	Path string
	// text of a partText or partRefusal; a partFile with a text source.
	Text string
	// cache is a cache mark on the part: Anthropic cache_control or OpenAI
	// prompt_cache_breakpoint, under that name (CONVERT-MATRIX D7).
	Cache *Param
	// url is an image URL (http(s) or data URL) or a file URL.
	URL    string
	FileID string
	// detail is an image detail other than auto.
	Detail *Param
	// data is a file's content as a data URL; filename its name.
	Data, Filename string
	// declaredType is the media type the client declared for a URL source
	// (an Anthropic document URL is a PDF); a builder labelling the media
	// falls back to it when the content does not say.
	DeclaredType string
	Call         *Call
	Result       *Result
	// signature is an upstream reasoning signature of an assistant text,
	// tool call or thinking part, as the upstream issued it (a Gemini
	// thoughtSignature, an Anthropic thinking signature): the one the
	// client sent back (with sigPath), or one a gts1 value gave back
	// (unsign). A builder that carries signatures writes it on the part
	// instead of a bypass.
	Signature string
	// signedBy is who issued signature (IR v1 signed_by): the client's
	// platform without a binding for one the client sent back as it was,
	// Gemini under the issuing account's binding for one out of a gts1
	// value.
	SignedBy Signer
	// sigPath is where the client gave signature, when that is not path
	// (a Gemini part's thoughtSignature); a signature left out is a loss
	// there.
	SigPath string
	// sealed is the sealed reasoning of a partThinking as the client sent
	// it back (an Anthropic redacted_thinking block, a Responses reasoning
	// item); sealedBy the platform that sealed it.
	Sealed   json.RawMessage
	SealedBy string
	// gts1 is the gts1 signature of the Anthropic thinking block the
	// client placed this part's signature in (CONVERT-MATRIX §9.10),
	// as the client sent it; unsign reads it.
	GTS1 string
	// ImageRole is what an image part is to the request: an input (the
	// zero value), or the mask of an image edit.
	ImageRole ImageRole
}

// ImageRole is the role of an image part (IR v1.1 Image.role).
type ImageRole uint8

const (
	ImageInput ImageRole = iota
	ImageMask
)

// Call is a tool call: Args is JSON for a function, the free-form
// input for a custom tool.
type Call struct {
	ID, Name, Kind, Args string
}

// Result is a tool result: text, image and file parts.
type Result struct {
	ID      string
	Parts   []Part
	IsError bool
	// errorPath is where the client marked the result an error.
	ErrorPath string
	// unanswering marks a Gemini functionResponse that answers no call of
	// the conversation: Gemini pairs responses with calls by name and
	// order, so such a result has no call id to stand on. It becomes user
	// content like any result without its call (pairTools).
	Unanswering bool
}

// Format is the requested output format.
type Format struct {
	Path              string
	Type              string // text | json_object | json_schema
	Name, Description string
	Schema            any
	// strict is set when the client gave it.
	Strict *bool
}

// Reasoning is the requested reasoning.
type Reasoning struct {
	Path string
	// effort is an OpenAI effort: none, minimal, low, medium, high, xhigh.
	Effort string
	// budget is the client's thinking budget in tokens (Anthropic
	// thinking.budget_tokens); 0 when it gave an effort instead. A builder
	// taking a token budget uses it rather than the effort's.
	Budget int64
}

// Tool is a tool definition.
type Tool struct {
	Path              string
	Kind              string // function | custom | web_search
	Name, Description string
	Schema            any // function parameters
	// details are definition details a target may not carry: strict,
	// cache_control, a custom tool's format, web search options
	// (search_context_size, allowed_domains, blocked_domains, max_uses).
	Details []Param
	// location is a web search user location: city, country, region,
	// timezone.
	Location map[string]any
}

// Choice is a tool choice.
type Choice struct {
	Path string
	Mode string // auto | none | required | tool | allowed
	// name of a mode tool choice.
	Name string
	// allowed names the tools of a mode allowed choice; allowedMode is
	// auto or required.
	Allowed     []string
	AllowedMode string
}

// toolKind returns the kind of the declared tool name ("function" when
// undeclared).
func (c *Request) toolKind(name string) string {
	for _, t := range c.Tools {
		if t.Name == name {
			return t.Kind
		}
	}
	return ToolFunction
}

// Location fields of a web search tool, the same in all three protocols.
var searchLocationFields = []string{"city", "country", "region", "timezone"}

// effortBudget maps an OpenAI reasoning effort to an Anthropic thinking
// budget (CONVERT-MATRIX §9.4).
var effortBudget = map[string]int64{"minimal": 2048, "low": 2048, "medium": 8192, "high": 24576, "xhigh": 32768}

// budgetEffort maps an Anthropic thinking budget to an OpenAI effort.
func budgetEffort(budget int64) string {
	switch {
	case budget <= 2048:
		return "low"
	case budget <= 8192:
		return "medium"
	}
	return "high"
}

// canonParse reads a client request; canonBuild writes an upstream request.
type (
	canonParse func(in ParseInput, l *losses) (*Request, error)
	canonBuild func(c *Request, opt buildOpts, l *losses) (any, error)
)

// leaveOut takes out of a parsed request what no built-in builder writes,
// each as the loss it is at the client's path:
//
//   - reasoning history (thinking parts, and the signatures the client sent
//     back on other parts): reasoning state does not cross platforms
//     (CONVERT-MATRIX §3.2), and no built-in pair stays within one with an
//     upstream that takes it back. A message that was reasoning only goes
//     with it. A signature a gts1 value gave back (unsign) stays: the
//     builder of its family decides.
//
// The parsed request itself, before this, is the whole of what the client
// sent: that is what goes out on the wire format.
func leaveOut(c *Request, l *losses) {
	msgs := make([]Message, 0, len(c.Msgs))
	for _, m := range c.Msgs {
		kept := make([]Part, 0, len(m.Parts))
		for _, p := range m.Parts {
			if p.SigPath != "" {
				l.add(LossReasoning, p.SigPath)
				p.Signature, p.SigPath, p.SignedBy = "", "", Signer{}
			}
			if p.Kind == PartThinking {
				l.add(LossReasoning, p.Path)
				continue
			}
			kept = append(kept, p)
		}
		if len(kept) == 0 && len(m.Parts) > 0 {
			continue
		}
		m.Parts = kept
		msgs = append(msgs, m)
	}
	c.Msgs = msgs
}

// thinkingPart is a part of reasoning history at path.
func thinkingPart(path, text, signature string) Part {
	return Part{Kind: PartThinking, Path: path, Text: text, Signature: signature}
}

// asRequestError wraps a conversion failure as RequestError.
func asRequestError(err error) error {
	if _, ok := err.(*RequestError); ok {
		return err
	}
	return &RequestError{Cause: err}
}

// ---------------------------------------------------------------- JSON

// members drops the null members of o (null means "not set") and returns
// the others' names, sorted so failures are deterministic.
func members(o jobject) []string {
	names := make([]string, 0, len(o))
	for k, v := range o {
		if v == nil {
			delete(o, k)
			continue
		}
		names = append(names, k)
	}
	slices.Sort(names)
	return names
}

// dropUnknown removes the null members of o and the members not listed,
// reporting each removed non-null member's path to drop.
func dropUnknown(o jobject, path string, drop func(path string), names ...string) {
	for _, k := range members(o) {
		if !slices.Contains(names, k) {
			delete(o, k)
			drop(path + "." + k)
		}
	}
}

// keepOther is dropUnknown recording "other" losses.
func keepOther(o jobject, path string, l *losses, names ...string) {
	dropUnknown(o, path, func(p string) { l.add(LossOther, p) }, names...)
}

// textOrParts reads a content that is a string or an array of parts.
func textOrParts(v any, path string) (string, []any, bool, error) {
	if s, ok := v.(string); ok {
		return s, nil, true, nil
	}
	parts, err := jlist(v, path)
	if err != nil {
		return "", nil, false, cfail(path, "expected string or content parts")
	}
	return "", parts, false, nil
}

// optStrings reads the optional string members of o named by dst.
func optStrings(o jobject, path string, dst map[string]*string) error {
	for _, k := range slices.Sorted(maps.Keys(dst)) {
		if x, ok := o[k]; ok {
			s, err := jstr(x, path+"."+k)
			if err != nil {
				return err
			}
			*dst[k] = s
		}
	}
	return nil
}

// numberParam records a numeric member.
func (c *Request) numberParam(name, path string, v any) error {
	if _, err := jnumber(v, path); err != nil {
		return err
	}
	c.param(name, path, v)
	return nil
}

// stringParam records a string member.
func (c *Request) stringParam(name, path string, v any) error {
	s, err := jstr(v, path)
	if err != nil {
		return err
	}
	c.param(name, path, s)
	return nil
}

// boolParam records a boolean member.
func (c *Request) boolParam(name, path string, v any) error {
	b, err := jbool(v, path)
	if err != nil {
		return err
	}
	c.param(name, path, b)
	return nil
}

// stopParam records stop sequences given as a string or a string array; an
// empty value means none.
func (c *Request) stopParam(path string, v any) error {
	list := []any{v}
	if _, isStr := v.(string); !isStr {
		var err error
		if list, err = jlist(v, path); err != nil {
			return cfail(path, "expected string or string array")
		}
	}
	stops := make([]any, 0, len(list))
	for i, s := range list {
		str, err := jstr(s, jpos(path, i))
		if err != nil {
			return err
		}
		if str != "" {
			stops = append(stops, str)
		}
	}
	if len(stops) > 0 {
		c.param("stop", path, stops)
	}
	return nil
}

// maxTokensParam records the output limit at path.
func (c *Request) maxTokensParam(path string, v any) error {
	n, err := jint(v, path, 1, 1<<31-1)
	if err != nil {
		return err
	}
	c.MaxTokens, c.MaxPath = n, path
	return nil
}

// isMedia reports an image or a file part.
func (p Part) isMedia() bool { return p.Kind == PartImage || p.Kind == PartFile }

// isHTTPURL reports whether a media reference is an http(s) URL.
func isHTTPURL(url string) bool {
	return strings.HasPrefix(url, "https://") || strings.HasPrefix(url, "http://")
}

// dataURL is "data:<mime>;base64,<data>".
func dataURL(mime, data string) string { return "data:" + mime + ";base64," + data }

// parseDataURL splits "data:<mime>;base64,<data>".
func parseDataURL(url string) (mime, data string, ok bool) {
	meta, data, found := strings.Cut(url, ",")
	if !found || !strings.HasPrefix(meta, "data:") || !strings.HasSuffix(meta, ";base64") {
		return "", "", false
	}
	return strings.TrimSuffix(strings.TrimPrefix(meta, "data:"), ";base64"), data, true
}

// textPart is a text part.
func textPart(text, path string) Part { return Part{Kind: PartText, Text: text, Path: path} }

// texts joins the text of parts.
func texts(parts []Part, sep string) string {
	list := make([]string, len(parts))
	for i, p := range parts {
		list[i] = p.Text
	}
	return strings.Join(list, sep)
}

// onlyText reports whether parts are all plain text without cache marks.
func onlyText(parts []Part) bool {
	for _, p := range parts {
		if p.Kind != PartText || p.Cache != nil {
			return false
		}
	}
	return true
}

// unsign reads the values of the codec a client sent back (SignatureCodec,
// IR v1 signed_by): a tool call and its result get their original id back,
// and the signature a value carries goes on its part under its issuer. A
// signature the client sent back as the upstream wrote it is signed by the
// client's platform, account unknown. A value of the codec that gives
// nothing back (SigForeign) is a reasoning loss where it stood.
// Unsign is unsign for a request parsed elsewhere than by a built-in
// protocol (a plugin's converter): it returns the losses.
func Unsign(c *Request, codec SignatureCodec) []Loss {
	var l losses
	unsign(c, codec, &l)
	return l.list
}

func unsign(c *Request, codec SignatureCodec, l *losses) {
	for _, m := range c.Msgs {
		for i := range m.Parts {
			unsignPart(&m.Parts[i], c.Platform, codec, l)
		}
	}
}

func unsignPart(p *Part, platform string, codec SignatureCodec, l *losses) {
	if p.Signature != "" {
		p.SignedBy = Signer{Family: platform}
	}
	switch p.Kind {
	case PartToolCall:
		s, state := unwrapToolID(codec, p.Call.ID)
		if state == SigOwn {
			call := *p.Call
			call.ID = s.ID
			p.Call = &call
		}
		p.restore(s, state, l)
	case PartToolResult:
		if s, state := unwrapToolID(codec, p.Result.ID); state == SigOwn {
			result := *p.Result
			result.ID = s.ID
			p.Result = &result
		}
	}
	s, state := unwrapThinking(codec, p.GTS1)
	p.restore(s, state, l)
}

// restore puts the signature of a value of the codec on the part, unless
// the part has one of its own.
func (p *Part) restore(s Signed, state SigState, l *losses) {
	switch {
	case state == SigForeign:
		l.add(LossReasoning, cmp.Or(p.SigPath, p.Path))
	case state == SigOwn && p.Signature == "" && s.Signature != "":
		p.Signature, p.SignedBy = s.Signature, s.By
	}
}
