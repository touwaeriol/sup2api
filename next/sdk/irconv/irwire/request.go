package irwire

import (
	"fmt"

	"google.golang.org/protobuf/proto"

	"github.com/Sub2API-Devs/sup2api/next/sdk/gen/irv1"
	"github.com/Sub2API-Devs/sup2api/next/sdk/irconv/canon"
)

// Envelope is what travels with a request on the wire beside the request
// form itself.
type Envelope struct {
	// Version is the IR version negotiated with the converter; empty means
	// Version of this package.
	Version string
	// UpstreamModel is the model the request goes upstream with (the
	// client's after the account's mapping).
	UpstreamModel string
	// Losses are the losses the parse recorded.
	Losses []canon.Loss
}

// EncodeRequest writes a request in the wire format.
func EncodeRequest(c *canon.Request, env Envelope) *irv1.Request {
	e := reqEncoder{family: c.Platform}
	w := &irv1.Request{
		IrVersion:   orPath(env.Version, Version),
		Model:       env.UpstreamModel,
		ClientModel: c.Model,
		Stream:      c.Stream,
		System:      e.parts(c.System),
		ToolChoice:  encodeChoice(c.Choice),
		Format:      encodeFormat(c.Format),
		LastIsTurn:  c.LastIsTurn,
		SrcProtocol: c.Protocol,
		Losses:      EncodeLosses(env.Losses),
		Task:        tasks.wire(c.Task),
		Embed:       encodeEmbed(c.Embed),
		Output:      encodeOutput(c.Output),
	}
	for _, m := range c.Msgs {
		w.Messages = append(w.Messages, &irv1.Message{Role: roles.wire(m.Role), Parts: e.parts(m.Parts), UpstreamId: m.UpstreamID, Src: m.Path})
	}
	for _, t := range c.Tools {
		w.Tools = append(w.Tools, e.tool(t))
	}
	w.Sampling = e.sampling(c)
	w.Service = e.service(c.Service)
	w.Reasoning = e.reasoning(c)
	for _, x := range c.Ext {
		e.ext = append(e.ext, &irv1.Ext{Family: x.Platform, Key: x.Name, Raw: rawJSON(x.Value), Src: x.Path})
	}
	// The params their fields could not hold come first, as the client gave
	// them before any second value of the same name.
	w.Ext = append(append(e.spilled, e.ext...), e.reply(c.Reply)...)
	return w
}

// DecodeRequest reads a request from the wire format. It fails on a request
// a converter must not produce: a message without a role, a part without a
// kind, a member that is not JSON.
func DecodeRequest(w *irv1.Request) (*canon.Request, Envelope, error) {
	c := &canon.Request{
		Platform:   builtinPlatform(w.GetSrcProtocol()),
		Protocol:   w.GetSrcProtocol(),
		Model:      w.GetClientModel(),
		Stream:     w.GetStream(),
		LastIsTurn: w.GetLastIsTurn(),
	}
	env := Envelope{Version: w.GetIrVersion(), UpstreamModel: w.GetModel(), Losses: DecodeLosses(w.GetLosses())}
	task, ok := tasks.canon(w.GetTask())
	if !ok {
		return nil, env, fmt.Errorf("irwire: request has a task this version does not know")
	}
	c.Task, c.Embed, c.Output = task, decodeEmbed(w.GetEmbed()), decodeOutput(w.GetOutput())
	var err error
	if c.System, err = decodeParts(w.GetSystem(), "system"); err != nil {
		return nil, env, err
	}
	for i, m := range w.GetMessages() {
		at := fmt.Sprintf("messages[%d]", i)
		role, ok := roles.canon(m.GetRole())
		if !ok {
			return nil, env, fmt.Errorf("irwire: %s has no role", at)
		}
		parts, err := decodeParts(m.GetParts(), at+".parts")
		if err != nil {
			return nil, env, err
		}
		c.Msgs = append(c.Msgs, canon.Message{Role: role, Path: m.GetSrc(), Parts: parts, UpstreamID: m.GetUpstreamId()})
	}
	for i, t := range w.GetTools() {
		tool, err := decodeTool(t, fmt.Sprintf("tools[%d]", i))
		if err != nil {
			return nil, env, err
		}
		c.Tools = append(c.Tools, tool)
	}
	if c.Choice, err = decodeChoice(w.GetToolChoice()); err != nil {
		return nil, env, err
	}
	if c.Format, err = decodeFormat(w.GetFormat()); err != nil {
		return nil, env, err
	}
	decodeSampling(c, w.GetSampling())
	decodeService(&c.Service, w.GetService())
	decodeReasoning(c, w.GetReasoning())
	for i, x := range w.GetExt() {
		v, err := decodeJSON(x.GetRaw(), fmt.Sprintf("ext[%d].raw", i))
		if err != nil {
			return nil, env, err
		}
		if restoreEffort(c, x, v) || restoreReply(&c.Reply, x, v) {
			continue
		}
		c.Ext = append(c.Ext, canon.Ext{Platform: x.GetFamily(), Param: canon.Param{Name: x.GetKey(), Path: orPath(x.GetSrc(), x.GetKey()), Value: v}})
	}
	return c, env, nil
}

// builtinPlatform is the platform of a built-in protocol; empty for a
// plugin's, whose caller knows the plugin.
func builtinPlatform(protocol string) string {
	for _, p := range []string{canon.PlatformOpenAI, canon.PlatformAnthropic, canon.PlatformGemini} {
		if len(protocol) > len(p) && protocol[:len(p)] == p && protocol[len(p)] == '.' {
			return p
		}
	}
	return ""
}

// EncodeLosses and DecodeLosses map losses; a wire loss of a category this
// version does not know is an "other" loss. The in-process form has no hop
// (a conversion is one step): the step a wire loss names is kept in front
// of its note ("step: note"), so what a plugin converter reported reaches
// the log whole.
func EncodeLosses(list []canon.Loss) []*irv1.Loss {
	var out []*irv1.Loss
	for _, l := range list {
		out = append(out, &irv1.Loss{Category: lossCategories.wire(string(l.Category)), Path: l.Path, Note: l.Note})
	}
	return out
}

func DecodeLosses(list []*irv1.Loss) []canon.Loss {
	var out []canon.Loss
	for _, w := range list {
		category, ok := lossCategories.canon(w.GetCategory())
		if !ok {
			category = string(canon.LossOther)
		}
		out = append(out, canon.Loss{Category: canon.LossCategory(category), Path: w.GetPath(), Note: lossNote(w)})
	}
	return out
}

// lossNote is the note of a wire loss, after the step it names.
func lossNote(w *irv1.Loss) string {
	hop, note := w.GetHop(), w.GetNote()
	switch {
	case hop == "":
		return note
	case note == "":
		return hop
	}
	return hop + ": " + note
}

// reqEncoder holds what encoding a request collects on the way.
type reqEncoder struct {
	// family is the client's platform: the family of what it sent.
	family string
	// spilled are the typed params whose value their field cannot hold;
	// ext the request's own.
	spilled, ext []*irv1.Ext
}

// spill sends a param as an Ext under its name.
func (e *reqEncoder) spill(p *canon.Param) {
	e.spilled = append(e.spilled, e.asExt(*p))
}

func (e *reqEncoder) asExt(p canon.Param) *irv1.Ext {
	return &irv1.Ext{Family: e.family, Key: p.Name, Raw: rawJSON(p.Value), Src: p.Path}
}

// orNil is m, or nil when nothing in it is set.
func orNil[M proto.Message](m M) M {
	if proto.Size(m) == 0 {
		var none M
		return none
	}
	return m
}

// ---------------------------------------------------------------- params

// setParam puts a typed param in its wire field, or spills it.
func setParam[T any](e *reqEncoder, p *canon.Param, read func(any) (T, bool), dst **T) {
	if p == nil {
		return
	}
	if v, ok := read(p.Value); ok {
		*dst = &v
		return
	}
	e.spill(p)
}

func asBool(v any) (bool, bool)     { b, ok := v.(bool); return b, ok }
func asString(v any) (string, bool) { s, ok := v.(string); return s, ok && s != "" }

func (e *reqEncoder) sampling(c *canon.Request) *irv1.Sampling {
	s, in := &irv1.Sampling{}, c.Sampling
	if c.MaxTokens > 0 {
		s.MaxTokens = &c.MaxTokens
	}
	setParam(e, in.Temperature, asFloat, &s.Temperature)
	setParam(e, in.TopP, asFloat, &s.TopP)
	setParam(e, in.TopK, asInt, &s.TopK)
	setParam(e, in.Seed, asInt, &s.Seed)
	setParam(e, in.PresencePenalty, asFloat, &s.PresencePenalty)
	setParam(e, in.FrequencyPenalty, asFloat, &s.FrequencyPenalty)
	setParam(e, in.ParallelToolCalls, asBool, &s.ParallelToolCalls)
	if in.Stop != nil {
		var ok bool
		if s.Stop, ok = asStrings(in.Stop.Value); !ok {
			e.spill(in.Stop)
		}
	}
	return orNil(s)
}

func decodeSampling(c *canon.Request, s *irv1.Sampling) {
	if s == nil {
		return
	}
	param := func(name string, v any) *canon.Param {
		return &canon.Param{Name: name, Path: "sampling." + name, Value: v}
	}
	if s.MaxTokens != nil {
		c.MaxTokens, c.MaxPath = s.GetMaxTokens(), "sampling.max_tokens"
	}
	out := &c.Sampling
	if s.Temperature != nil {
		out.Temperature = param(canon.ParamTemperature, floatValue(s.GetTemperature()))
	}
	if s.TopP != nil {
		out.TopP = param(canon.ParamTopP, floatValue(s.GetTopP()))
	}
	if s.TopK != nil {
		out.TopK = param(canon.ParamTopK, intValue(s.GetTopK()))
	}
	if s.Seed != nil {
		out.Seed = param(canon.ParamSeed, intValue(s.GetSeed()))
	}
	if s.PresencePenalty != nil {
		out.PresencePenalty = param(canon.ParamPresencePenalty, floatValue(s.GetPresencePenalty()))
	}
	if s.FrequencyPenalty != nil {
		out.FrequencyPenalty = param(canon.ParamFrequencyPenalty, floatValue(s.GetFrequencyPenalty()))
	}
	if s.ParallelToolCalls != nil {
		out.ParallelToolCalls = param(canon.ParamParallelToolCalls, s.GetParallelToolCalls())
	}
	if len(s.GetStop()) > 0 {
		out.Stop = param(canon.ParamStop, anyStrings(s.GetStop()))
	}
}

// serviceFields pairs each service param with its wire field.
func serviceFields(in *canon.Service, w *irv1.Service) []struct {
	name  string
	param **canon.Param
	field *string
} {
	return []struct {
		name  string
		param **canon.Param
		field *string
	}{
		{canon.ParamServiceTier, &in.Tier, &w.Tier},
		{canon.ParamCacheKey, &in.CacheKey, &w.CacheKey},
		{canon.ParamSafetyIdentifier, &in.SafetyIdentifier, &w.SafetyIdentifier},
	}
}

func (e *reqEncoder) service(in canon.Service) *irv1.Service {
	w := &irv1.Service{}
	for _, f := range serviceFields(&in, w) {
		p := *f.param
		if p == nil {
			continue
		}
		if s, ok := asString(p.Value); ok {
			*f.field = s
		} else {
			e.spill(p)
		}
	}
	return orNil(w)
}

func decodeService(out *canon.Service, w *irv1.Service) {
	if w == nil {
		return
	}
	names := map[string]string{canon.ParamServiceTier: "tier", canon.ParamCacheKey: "cache_key", canon.ParamSafetyIdentifier: "safety_identifier"}
	for _, f := range serviceFields(out, w) {
		if *f.field != "" {
			*f.param = &canon.Param{Name: f.name, Path: "service." + names[f.name], Value: *f.field}
		}
	}
}

func (e *reqEncoder) reasoning(c *canon.Request) *irv1.Reasoning {
	w := &irv1.Reasoning{Src: c.ReasoningOff}
	if r := c.Reasoning; r != nil {
		w.Src = r.Path
		if w.Effort = efforts.wire(r.Effort); w.Effort == irv1.Reasoning_EFFORT_UNSPECIFIED && r.Effort != "" {
			// First of the ext: decoding takes it out again, and the rest
			// keeps its order.
			e.spilled = append([]*irv1.Ext{e.asExt(canon.Param{Name: extReasoningEffort, Path: r.Path, Value: r.Effort})}, e.spilled...)
		}
		if r.Budget > 0 {
			w.BudgetTokens = &r.Budget
		}
	}
	if c.ReasoningOff != "" {
		off := true
		w.Off = &off
	}
	if p := c.ReasoningSummary; p != nil {
		s, _ := p.Value.(string)
		if w.Summary = summaries.wire(s); w.Summary == irv1.Reasoning_SUMMARY_UNSPECIFIED {
			e.spill(p)
		}
	}
	return orNil(w)
}

// The keys of the Ext the options of the client's reply travel as (the wire
// format has no field for them): each is there, as true, when the option is
// set. They come last of the ext.
const (
	extIncludeUsage         = "reply.include_usage"
	extLegacyFunctions      = "reply.legacy_functions"
	extReasoningUnrequested = "reply.reasoning_unrequested"
)

func (e *reqEncoder) reply(o canon.ReplyOptions) []*irv1.Ext {
	var out []*irv1.Ext
	for _, opt := range []struct {
		key string
		set bool
	}{{extIncludeUsage, o.IncludeUsage}, {extLegacyFunctions, o.LegacyFunctions}, {extReasoningUnrequested, o.ReasoningUnrequested}} {
		if opt.set {
			out = append(out, e.asExt(canon.Param{Name: opt.key, Value: true}))
		}
	}
	return out
}

// restoreReply puts a reply option back; false when x is not one.
func restoreReply(o *canon.ReplyOptions, x *irv1.Ext, v any) bool {
	if v != true {
		return false
	}
	switch x.GetKey() {
	case extIncludeUsage:
		o.IncludeUsage = true
	case extLegacyFunctions:
		o.LegacyFunctions = true
	case extReasoningUnrequested:
		o.ReasoningUnrequested = true
	default:
		return false
	}
	return true
}

// extReasoningEffort is the key of the Ext an effort the enum does not name
// travels as (a client may send any word; a built-in builder writes it as it
// came).
const extReasoningEffort = "reasoning_effort"

// restoreEffort puts a spilled effort back; false when x is not one.
func restoreEffort(c *canon.Request, x *irv1.Ext, v any) bool {
	effort, ok := asString(v)
	if !ok || x.GetKey() != extReasoningEffort || (c.Reasoning != nil && c.Reasoning.Effort != "") {
		return false
	}
	if c.Reasoning == nil {
		c.Reasoning = &canon.Reasoning{Path: orPath(x.GetSrc(), "reasoning")}
	}
	c.Reasoning.Effort = effort
	return true
}

func decodeReasoning(c *canon.Request, w *irv1.Reasoning) {
	if w == nil {
		return
	}
	path := orPath(w.GetSrc(), "reasoning")
	effort, _ := efforts.canon(w.GetEffort())
	if effort != "" || w.BudgetTokens != nil {
		c.Reasoning = &canon.Reasoning{Path: path, Effort: effort, Budget: w.GetBudgetTokens()}
	}
	if w.GetOff() {
		c.ReasoningOff = path
	}
	if s, ok := summaries.canon(w.GetSummary()); ok {
		c.ReasoningSummary = &canon.Param{Name: canon.ParamReasoningSummary, Path: "reasoning.summary", Value: s}
	}
}

// ---------------------------------------------------------------- format, choice

func encodeFormat(f *canon.Format) *irv1.Format {
	if f == nil {
		return nil
	}
	return &irv1.Format{Type: formats.wire(f.Type), Name: f.Name, Description: f.Description, SchemaJson: rawJSON(f.Schema), Strict: f.Strict, Src: f.Path}
}

func decodeFormat(w *irv1.Format) (*canon.Format, error) {
	if w == nil {
		return nil, nil
	}
	typ, ok := formats.canon(w.GetType())
	if !ok {
		return nil, fmt.Errorf("irwire: format has no type")
	}
	schema, err := decodeJSON(w.GetSchemaJson(), "format.schema_json")
	if err != nil {
		return nil, err
	}
	return &canon.Format{Path: orPath(w.GetSrc(), "format"), Type: typ, Name: w.GetName(), Description: w.GetDescription(), Schema: schema, Strict: w.Strict}, nil
}

func encodeChoice(c *canon.Choice) *irv1.ToolChoice {
	if c == nil {
		return nil
	}
	return &irv1.ToolChoice{Mode: choiceModes.wire(c.Mode), Name: c.Name, Allowed: c.Allowed, AllowedMode: choiceModes.wire(c.AllowedMode), Src: c.Path}
}

func decodeChoice(w *irv1.ToolChoice) (*canon.Choice, error) {
	if w == nil {
		return nil, nil
	}
	mode, ok := choiceModes.canon(w.GetMode())
	if !ok {
		return nil, fmt.Errorf("irwire: tool_choice has no mode")
	}
	allowed, _ := choiceModes.canon(w.GetAllowedMode())
	return &canon.Choice{Path: orPath(w.GetSrc(), "tool_choice"), Mode: mode, Name: w.GetName(), Allowed: w.GetAllowed(), AllowedMode: allowed}, nil
}

// ---------------------------------------------------------------- task options

// positive is a pointer to n, nil for 0 (not given).
func positive(n int64) *int64 {
	if n == 0 {
		return nil
	}
	return &n
}

func encodeEmbed(e *canon.EmbedSpec) *irv1.EmbedSpec {
	if e == nil {
		return nil
	}
	return &irv1.EmbedSpec{Dimensions: positive(e.Dimensions), TaskType: e.TaskType, Titles: e.Titles, EncodingFormat: e.EncodingFormat}
}

func decodeEmbed(w *irv1.EmbedSpec) *canon.EmbedSpec {
	if w == nil {
		return nil
	}
	return &canon.EmbedSpec{Dimensions: w.GetDimensions(), TaskType: w.GetTaskType(), Titles: w.GetTitles(), EncodingFormat: w.GetEncodingFormat()}
}

func encodeOutput(o *canon.OutputSpec) *irv1.OutputSpec {
	if o == nil {
		return nil
	}
	w := &irv1.OutputSpec{Modalities: o.Modalities}
	if img := o.Image; img != nil {
		w.Image = &irv1.ImageSpec{N: positive(img.N), Size: img.Size, AspectRatio: img.AspectRatio, Quality: img.Quality,
			Background: img.Background, Format: img.Format, Compression: positive(img.Compression), PartialImages: positive(img.PartialImages)}
	}
	return w
}

func decodeOutput(w *irv1.OutputSpec) *canon.OutputSpec {
	if w == nil {
		return nil
	}
	o := &canon.OutputSpec{Modalities: w.GetModalities()}
	if img := w.GetImage(); img != nil {
		o.Image = &canon.ImageSpec{N: img.GetN(), Size: img.GetSize(), AspectRatio: img.GetAspectRatio(), Quality: img.GetQuality(),
			Background: img.GetBackground(), Format: img.GetFormat(), Compression: img.GetCompression(), PartialImages: img.GetPartialImages()}
	}
	return o
}
