package canon

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// ---------------------------------------------------------------- build

// Anthropic limits (CONVERT-MATRIX §9.4, D5).
const (
	claudeDefaultMaxTokens = 8192 // the required field's fallback
	claudeMinThinking      = 1024 // smallest budget_tokens
	claudeThinkingFloor    = 1280 // smallest derived max_tokens with thinking
)

// anthropicBuilder writes a Request as an Anthropic messages request.
type anthropicBuilder struct {
	c   *Request
	opt buildOpts
	l   *losses
	// usedIDs are the tool_use ids written so far.
	usedIDs map[string]bool
}

// aBlock is an Anthropic content block and the client path it came from.
type aBlock struct {
	o    jobject
	path string
}

// aMsg is an Anthropic message under construction.
type aMsg struct {
	role   string
	path   string // the first client message it holds
	blocks []aBlock
}

func (b aBlock) typ() string { return b.o["type"].(string) }

func buildAnthropicRequest(c *Request, opt buildOpts, l *losses) (any, error) {
	b := &anthropicBuilder{c: c, opt: opt, l: l, usedIDs: map[string]bool{}}
	out := jobject{"model": c.Model}
	system, msgs := b.conversation()
	if len(msgs) == 0 {
		return nil, cfail("messages", "at least one user or assistant message is required")
	}
	if len(system) > 0 {
		out["system"] = blockObjects(system)
	}
	b.tools(out)
	thinking := b.thinking(msgs, out)
	b.sampling(out, thinking)
	b.format(out)
	b.metadata(out)
	if c.Stream {
		out["stream"] = true
	}
	rendered := make([]any, len(msgs))
	for i, m := range msgs {
		rendered[i] = jobject{"role": m.role, "content": blockObjects(m.blocks)}
	}
	out["messages"] = rendered
	return out, nil
}

func blockObjects(bs []aBlock) []any {
	out := make([]any, len(bs))
	for i, b := range bs {
		out[i] = b.o
	}
	return out
}

// conversation returns the system blocks and the messages: user and
// assistant alternating, the tool results first in a user message. The
// normalize rules have made every tool_use answered by a tool_result right
// after its turn, and the conversation start with a user message.
func (b *anthropicBuilder) conversation() ([]aBlock, []aMsg) {
	system := b.textBlocks(b.c.System)
	var msgs []aMsg
	leading := true
	for _, m := range b.c.Msgs {
		if m.isSystem() {
			// System messages after the conversation started move into
			// the system prompt.
			if !leading {
				b.l.add(LossOther, m.Path)
			}
			system = append(system, b.textBlocks(m.Parts)...)
			continue
		}
		leading = false
		role := RoleUser
		if m.Role == RoleAssistant {
			role = RoleAssistant
		}
		msgs = appendMsg(msgs, aMsg{role: role, path: m.Path, blocks: b.blocks(m)})
	}
	return system, msgs
}

// appendMsg appends m, merging it into the last message of the same role.
// Tool results lead a user message.
func appendMsg(msgs []aMsg, m aMsg) []aMsg {
	if len(m.blocks) == 0 {
		return msgs // empty messages are left out
	}
	if n := len(msgs); n > 0 && msgs[n-1].role == m.role {
		msgs[n-1].blocks = append(msgs[n-1].blocks, m.blocks...)
	} else {
		msgs = append(msgs, m)
	}
	last := &msgs[len(msgs)-1]
	slices.SortStableFunc(last.blocks, func(x, y aBlock) int {
		return boolRank(x.typ() != "tool_result") - boolRank(y.typ() != "tool_result")
	})
	return msgs
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

// textBlocks writes system parts as text blocks; anything else in them,
// and cache marks, are lost.
func (b *anthropicBuilder) textBlocks(parts []Part) []aBlock {
	var out []aBlock
	for _, p := range parts {
		b.dropCache(p)
		switch {
		case p.Kind != PartText && p.Kind != PartRefusal:
			b.l.add(partLossCategory(p), p.Path)
		case p.Text != "":
			out = append(out, aBlock{o: jobject{"type": "text", "text": p.Text}, path: p.Path})
		}
	}
	return out
}

// dropCache records a cache mark as lost: cache marks do not cross between
// OpenAI and Anthropic (CONVERT-MATRIX D7).
func (b *anthropicBuilder) dropCache(p Part) {
	if p.Cache != nil {
		b.l.add(LossOther, p.Cache.Path)
	}
}

// partLossCategory is the loss category of dropping a part.
func partLossCategory(p Part) LossCategory {
	switch p.Kind {
	case PartImage:
		return LossImage
	case PartToolCall, PartToolResult:
		return LossTool
	}
	return LossOther
}

// blocks writes the parts of a user, assistant or tool message.
func (b *anthropicBuilder) blocks(m Message) []aBlock {
	var out []aBlock
	for _, p := range m.Parts {
		b.dropCache(p)
		if m.Role == RoleAssistant && (p.Kind == PartImage || p.Kind == PartFile) {
			// An assistant message holds no image or document.
			b.l.add(partLossCategory(p), p.Path)
			continue
		}
		if o := b.block(p); o != nil {
			out = append(out, aBlock{o: o, path: p.Path})
		}
	}
	return out
}

// block writes one part, nil when it is left out.
func (b *anthropicBuilder) block(p Part) jobject {
	switch p.Kind {
	case PartText, PartRefusal:
		if p.Text == "" {
			return nil
		}
		return jobject{"type": "text", "text": p.Text}
	case PartImage:
		return b.image(p)
	case PartFile:
		return b.document(p)
	case PartToolCall:
		return b.toolUse(p)
	case PartToolResult:
		return b.toolResult(p)
	}
	return nil
}

// anthropicImageTypes are the media types Anthropic accepts for images.
var anthropicImageTypes = map[string]bool{"image/jpeg": true, "image/png": true, "image/gif": true, "image/webp": true}

func (b *anthropicBuilder) image(p Part) jobject {
	if p.Detail != nil {
		b.l.add(LossImage, p.Detail.Path)
	}
	src := mediaSource(p.URL, anthropicImageTypes)
	if src == nil {
		b.l.add(LossImage, p.Path)
		return nil
	}
	return jobject{"type": "image", "source": src}
}

// mediaSource returns the Anthropic source of an http(s) URL or a data URL
// of an accepted media type, nil otherwise.
func mediaSource(url string, types map[string]bool) jobject {
	if isHTTPURL(url) {
		return jobject{"type": "url", "url": url}
	}
	mime, data, ok := parseDataURL(url)
	if !ok || !types[mime] {
		return nil
	}
	return jobject{"type": "base64", "media_type": mime, "data": data}
}

// document writes a file part: a PDF (data or URL) or plain text data; a
// file id names an OpenAI file Anthropic does not know.
func (b *anthropicBuilder) document(p Part) jobject {
	var src jobject
	switch {
	case p.URL != "":
		src = jobject{"type": "url", "url": p.URL}
	case p.Data != "":
		src = mediaSource(p.Data, map[string]bool{"application/pdf": true})
		if mime, data, _ := parseDataURL(p.Data); src == nil && mime == "text/plain" {
			if text, err := base64.StdEncoding.DecodeString(data); err == nil {
				src = jobject{"type": "text", "media_type": "text/plain", "data": string(text)}
			}
		}
	}
	if src == nil {
		b.l.add(LossOther, p.Path)
		return nil
	}
	doc := jobject{"type": "document", "source": src}
	if p.Filename != "" {
		doc["title"] = p.Filename
	}
	return doc
}

// anthropicToolIDPattern is what Anthropic accepts as a tool_use id.
var anthropicToolIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// anthropicToolID rewrites a client tool call id Anthropic would reject,
// deterministically so a call and its result agree: invalid characters
// become "_" and an 8-digit hash of the original keeps ids distinct.
func anthropicToolID(id string) string {
	if anthropicToolIDPattern.MatchString(id) {
		return id
	}
	sum := sha1.Sum([]byte(id))
	clean := strings.Map(func(r rune) rune {
		if r < 128 && anthropicToolIDPattern.MatchString(string(r)) {
			return r
		}
		return '_'
	}, id)
	return clean + "_" + hex.EncodeToString(sum[:])[:8]
}

// customInputSchema is the input of a custom tool sent as a function.
var customInputSchema = jobject{"type": "object", "properties": jobject{"input": jobject{"type": "string"}},
	"required": []any{"input"}}

func (b *anthropicBuilder) toolUse(p Part) jobject {
	call := p.Call
	id := anthropicToolID(call.ID)
	if b.usedIDs[id] {
		b.l.add(LossTool, p.Path) // Anthropic tool_use ids are unique
		return nil
	}
	b.usedIDs[id] = true
	var input any = jobject{"input": call.Args}
	if call.Kind != ToolCustom {
		input = b.toolInput(call.Args, p.Path)
	}
	return jobject{"type": "tool_use", "id": id, "name": call.Name, "input": input}
}

// toolInput parses function arguments; arguments that are not a JSON object
// become {} (a tool loss), empty arguments are {}.
func (b *anthropicBuilder) toolInput(args, path string) jobject {
	if strings.TrimSpace(args) == "" {
		return jobject{}
	}
	o, err := decodeJObject([]byte(args), path)
	if err != nil {
		b.l.add(LossTool, path+".arguments")
		return jobject{}
	}
	return o
}

func (b *anthropicBuilder) toolResult(p Part) jobject {
	r := p.Result
	o := jobject{"type": "tool_result", "tool_use_id": anthropicToolID(r.ID)}
	var content []any
	for _, part := range r.Parts {
		b.dropCache(part)
		switch part.Kind {
		case PartText, PartRefusal, PartImage, PartFile:
			if x := b.block(part); x != nil {
				content = append(content, x)
			}
		default:
			b.l.add(LossOther, part.Path)
		}
	}
	if len(content) > 0 {
		o["content"] = content
	}
	if r.IsError {
		o["is_error"] = true
	}
	return o
}

// tools writes the tool definitions and tool_choice.
func (b *anthropicBuilder) tools(out jobject) {
	var tools []any
	for _, t := range b.c.Tools {
		tools = append(tools, b.tool(t))
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}
	if choice := b.toolChoice(len(tools) > 0); choice != nil {
		out["tool_choice"] = choice
	}
}

func (b *anthropicBuilder) tool(t Tool) jobject {
	for _, d := range t.Details {
		// strict: false is the default; other details have no Anthropic
		// equivalent (a custom tool's grammar, search_context_size, ...).
		if d.Name == "strict" && d.Value == false {
			continue
		}
		if !(t.Kind == ToolWebSearch && slices.Contains(anthropicSearchFields, d.Name)) {
			b.l.add(LossOther, d.Path)
		}
	}
	switch t.Kind {
	case "web_search":
		o := jobject{"type": "web_search_20250305", "name": "web_search"}
		for _, d := range t.Details {
			if slices.Contains(anthropicSearchFields, d.Name) {
				o[d.Name] = d.Value
			}
		}
		if len(t.Location) > 0 {
			o["user_location"] = locationFields(jobject{"type": "approximate"}, t.Location)
		}
		return o
	case ToolCustom:
		if b.c.customTools == nil {
			b.c.customTools = map[string]bool{}
		}
		b.c.customTools[t.Name] = true
	}
	o := jobject{"name": t.Name, "input_schema": t.Schema}
	if t.Kind == ToolCustom {
		o["input_schema"] = customInputSchema
	} else if t.Schema == nil {
		o["input_schema"] = jobject{"type": "object"}
	}
	if t.Description != "" {
		o["description"] = t.Description
	}
	return o
}

// anthropicSearchFields are the web search options Anthropic takes as is.
var anthropicSearchFields = []string{"allowed_domains", "blocked_domains", "max_uses"}

// toolChoice writes tool_choice with parallel_tool_calls folded in; nil
// when there is nothing to say.
func (b *anthropicBuilder) toolChoice(hasTools bool) jobject {
	ch := b.c.Choice
	parallel, hasParallel := b.c.take("parallel_tool_calls")
	if !hasTools {
		// Without tools a choice other than none or auto cannot be kept.
		if ch != nil && ch.Mode != "none" && ch.Mode != "auto" {
			b.l.add(LossTool, ch.Path)
		}
		return nil
	}
	o := jobject{"type": "auto"}
	if ch != nil {
		o = b.choiceObject(ch)
	}
	if o["type"] == "none" {
		return o // parallel calls are moot; none takes no options
	}
	if (hasParallel && parallel.Value == false) || (!hasParallel && b.c.Reply.LegacyFunctions) {
		o["disable_parallel_tool_use"] = true
	}
	if ch == nil && len(o) == 1 {
		return nil
	}
	return o
}

func (b *anthropicBuilder) choiceObject(ch *Choice) jobject {
	switch ch.Mode {
	case "none", "auto":
		return jobject{"type": ch.Mode}
	case "required":
		return jobject{"type": "any"}
	case "tool":
		if slices.ContainsFunc(b.c.Tools, func(t Tool) bool { return t.Name == ch.Name }) {
			return jobject{"type": "tool", "name": ch.Name}
		}
	case "allowed":
		// Anthropic cannot restrict the tools: the restriction is relaxed.
		b.l.add(LossTool, ch.Path)
		if ch.AllowedMode == "required" {
			return jobject{"type": "any"}
		}
		return jobject{"type": "auto"}
	}
	b.l.add(LossTool, ch.Path)
	return jobject{"type": "auto"}
}

// thinking writes thinking and max_tokens (CONVERT-MATRIX §9.4, D5) and
// reports whether thinking is on.
func (b *anthropicBuilder) thinking(msgs []aMsg, out jobject) bool {
	// Anthropic thinking is always visible: a summary request is met.
	b.c.take("reasoning_summary")
	budget := b.budget()
	if budget > 0 && b.thinkingBlocked(msgs, out) {
		b.l.add(LossReasoning, b.c.Reasoning.Path)
		budget = 0
	}
	maxTokens := b.c.MaxTokens
	if maxTokens == 0 {
		maxTokens = b.defaultMaxTokens()
		if budget > 0 {
			maxTokens = max(maxTokens, budget+1, claudeThinkingFloor)
		}
	}
	out["max_tokens"] = maxTokens
	if budget == 0 {
		return false
	}
	out["thinking"] = jobject{"type": "enabled", "budget_tokens": budget}
	return true
}

// budget returns the thinking budget the client's reasoning effort asks
// for, 0 for none. Thinking counts against the client's output limit: the
// budget takes three quarters of it at most, leaving the rest for the
// answer; below Anthropic's minimum thinking is off (a reasoning loss).
func (b *anthropicBuilder) budget() int64 {
	r := b.c.Reasoning
	if r == nil || r.Effort == "none" {
		return 0
	}
	budget, ok := effortBudget[r.Effort]
	if ok && b.c.MaxTokens > 0 {
		budget = min(budget, b.c.MaxTokens*3/4)
	}
	if !ok || budget < claudeMinThinking {
		b.l.add(LossReasoning, r.Path)
		return 0
	}
	return budget
}

// thinkingBlocked reports whether Anthropic would reject thinking: the
// tool choice forces a tool, or the last assistant message calls tools
// without a signed thinking block of its own (converted history never has
// one, CONVERT-MATRIX §3.2).
func (b *anthropicBuilder) thinkingBlocked(msgs []aMsg, out jobject) bool {
	if tc, ok := out["tool_choice"].(jobject); ok && (tc["type"] == "any" || tc["type"] == "tool") {
		return true
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].role != RoleAssistant {
			continue
		}
		bs := msgs[i].blocks
		calls := slices.ContainsFunc(bs, func(x aBlock) bool { return x.typ() == "tool_use" })
		signed := slices.ContainsFunc(bs, func(x aBlock) bool { return x.typ() == "thinking" && x.o["signature"] != nil })
		return calls && !signed
	}
	return false
}

func (b *anthropicBuilder) defaultMaxTokens() int64 {
	if f := b.opt.ClaudeDefaultMaxTokens; f != nil {
		if n := f(b.c.Model); n > 0 {
			return int64(n)
		}
	}
	return claudeDefaultMaxTokens
}

// sampling writes temperature (Anthropic takes 0-1), top_p (without a
// temperature only), top_k and stop sequences. Thinking takes no sampling
// parameters.
func (b *anthropicBuilder) sampling(out jobject, thinking bool) {
	for _, name := range []string{"temperature", "top_p", "top_k"} {
		p, ok := b.c.take(name)
		switch {
		case !ok:
		case thinking, name == "top_p" && out["temperature"] != nil:
			// Current Claude models take temperature or top_p, not both.
			b.l.add(LossOther, p.Path)
		case name == "temperature" && numberAbove(p.Value, 1):
			b.l.add(LossOther, p.Path)
			out[name] = 1
		default:
			out[name] = p.Value
		}
	}
	if p, ok := b.c.take("stop"); ok {
		out["stop_sequences"] = p.Value
	}
}

// numberAbove reports a JSON number greater than limit.
func numberAbove(v any, limit float64) bool {
	n, _ := v.(json.Number)
	f, err := n.Float64()
	return err == nil && f > limit
}

// format writes a json_schema output format; Anthropic decoding is always
// constrained, so a non-strict schema or a description is lost.
func (b *anthropicBuilder) format(out jobject) {
	f := b.c.Format
	if f == nil || f.Type == "text" {
		return
	}
	if f.Type != "json_schema" || f.Schema == nil || !schemaRootObject(f.Schema) {
		b.l.add(LossOther, f.Path)
		return
	}
	if f.Description != "" {
		b.l.add(LossOther, f.Path+".description")
	}
	if f.Strict == nil || !*f.Strict {
		b.l.add(LossOther, f.Path+".strict")
	}
	// Anthropic wants every object closed; one that allowed additional
	// properties no longer does.
	schema, opened := closedSchema(f.Schema)
	if opened {
		b.l.add(LossOther, f.Path+".schema")
	}
	out["output_config"] = jobject{"format": jobject{"type": "json_schema", "schema": schema}}
}

// anthropicServiceTiers maps OpenAI service tiers to Anthropic ones.
var anthropicServiceTiers = map[string]string{"auto": "auto", "default": "standard_only"}

// metadata writes the user id and the service tier.
func (b *anthropicBuilder) metadata(out jobject) {
	user, ok := b.c.take("user")
	if !ok {
		user, ok = b.c.take("safety_identifier")
	}
	if ok {
		out["metadata"] = jobject{"user_id": user.Value}
	}
	if p, ok := b.c.take("service_tier"); ok {
		if tier, known := anthropicServiceTiers[p.Value.(string)]; known {
			out["service_tier"] = tier
		} else {
			b.l.add(LossOther, p.Path)
		}
	}
}

// ---------------------------------------------------------------- parse

// anthropicParser reads an Anthropic messages request into a Request.
type anthropicParser struct {
	c *Request
	l *losses
	// sig reads the signature values the core placed in the client's
	// history (nil: none are).
	sig SignatureCodec
	// shown: the client turned thinking on without omitting its text.
	shown bool
}

func parseAnthropicRequest(req ParseInput, l *losses) (*Request, error) {
	in, err := decodeJObject(req.Body, "request")
	if err != nil {
		return nil, err
	}
	p := &anthropicParser{c: &Request{Platform: PlatformAnthropic}, l: l, sig: req.Signature}
	for _, k := range members(in) {
		if err := p.member(k, in[k]); err != nil {
			return nil, err
		}
	}
	p.c.Reply.ReasoningUnrequested = p.reasoningUnrequested()
	if p.c.Model == "" {
		return nil, cfail("model", "expected nonempty string")
	}
	if len(p.c.Msgs) == 0 {
		return nil, cfail("messages", "at least one message is required")
	}
	return p.c, nil
}

func (p *anthropicParser) member(k string, v any) (err error) {
	c := p.c
	switch k {
	case "model":
		c.Model, err = jnonempty(v, k)
	case "messages":
		err = p.messages(v)
	case "system":
		c.System, err = p.content(v, k)
		c.System = slices.DeleteFunc(c.System, isBillingHeader)
	case "max_tokens":
		err = c.maxTokensParam(k, v)
	case "stream":
		c.Stream, err = jbool(v, k)
	case "temperature", "top_p", "top_k":
		err = c.numberParam(k, k, v)
	case "stop_sequences":
		err = c.stopParam(k, v)
	case "metadata":
		err = p.metadata(v)
	case "service_tier":
		err = p.serviceTier(v)
	case "speed":
		err = p.speed(v)
	case "thinking":
		err = p.thinking(v)
	case "output_config":
		err = p.outputConfig(v)
	case "tools":
		err = p.tools(v)
	case "tool_choice":
		err = p.toolChoice(v)
	case "mcp_servers":
		p.l.add(LossTool, k)
	default:
		// container, context_management, inference_geo, members added later
		p.l.add(LossOther, k)
	}
	return err
}

// billingHeaderPrefix starts the system text block Claude Code adds for
// Anthropic's billing. Its cch changes with every request, so another
// upstream would see a different prompt prefix each turn (its cache and
// session anchors miss). It is Anthropic's own, so a converted request
// leaves it out.
const billingHeaderPrefix = "x-anthropic-billing-header: "

// isBillingHeader reports Claude Code's billing header block, which no
// conversion carries.
func isBillingHeader(p Part) bool {
	return p.Kind == PartText && strings.HasPrefix(p.Text, billingHeaderPrefix)
}

func (p *anthropicParser) metadata(v any) error {
	o, err := jobj(v, "metadata")
	if err != nil {
		return err
	}
	for _, k := range members(o) {
		path := "metadata." + k
		if k != "user_id" {
			// Only an Anthropic upstream takes the rest.
			p.c.param(path, path, o[k])
		} else if err := p.c.stringParam("user", path, o[k]); err != nil {
			return err
		}
	}
	return nil
}

// openAIServiceTiers maps Anthropic service tiers to OpenAI ones.
var openAIServiceTiers = map[string]string{"auto": "auto", "standard_only": "default"}

func (p *anthropicParser) serviceTier(v any) error {
	s, err := jstr(v, "service_tier")
	if tier, ok := openAIServiceTiers[s]; ok {
		if p.c.Service.Tier == nil {
			p.c.param(ParamServiceTier, "service_tier", tier)
		}
	} else if err == nil {
		p.l.add(LossOther, "service_tier")
	}
	return err
}

// speed reads Anthropic's fast-mode switch as the OpenAI priority service
// tier, taking precedence over service_tier when fast; standard is the
// default and needs nothing.
func (p *anthropicParser) speed(v any) error {
	s, err := jstr(v, "speed")
	if err != nil {
		return err
	}
	switch s {
	case "fast":
		p.c.Service.Tier = &Param{Name: ParamServiceTier, Path: "speed", Value: "priority"}
	case "standard":
	default:
		p.l.add(LossOther, "speed")
	}
	return nil
}

// thinking reads the thinking configuration as an effort, keeping an
// enabled budget for builders taking tokens and a disabled one as
// reasoningOff; an explicit output_config.effort wins (outputConfig). A
// display of omitted or summarized is a param: a builder whose request
// honors it takes it (takeDisplay).
func (p *anthropicParser) thinking(v any) error {
	o, err := jobj(v, "thinking")
	if err != nil {
		return err
	}
	display := o["display"]
	if o["type"] != "disabled" && (display == "omitted" || display == "summarized") {
		delete(o, "display")
		p.c.param("thinking_display", "thinking.display", display)
	}
	keepOther(o, "thinking", p.l, "type", "budget_tokens")
	effort, budget := "", int64(0)
	switch o["type"] {
	case "enabled":
		var err error
		if budget, err = jint(o["budget_tokens"], "thinking.budget_tokens", 0, 1<<31-1); err != nil {
			return err
		}
		effort = budgetEffort(budget)
	case "adaptive":
		effort = "medium"
	case "disabled":
		if p.c.Reasoning == nil {
			p.c.ReasoningOff = "thinking"
		}
		return nil
	default:
		return cfail("thinking.type", "expected enabled, adaptive or disabled")
	}
	p.shown = display != "omitted"
	if p.c.Reasoning == nil {
		p.c.Reasoning = &Reasoning{Path: "thinking", Effort: effort, Budget: budget}
	}
	return nil
}

// reasoningUnrequested reports an effort whose thinking the client did not
// ask to see, once every member is read: output_config.effort says how much
// work the reply is worth, only thinking asks to see it. Thinking without a
// display counts as asking, whatever the model's own default is.
func (p *anthropicParser) reasoningUnrequested() bool { return p.c.Reasoning != nil && !p.shown }

func (p *anthropicParser) outputConfig(v any) error {
	const path = "output_config"
	o, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(o, path, p.l, "effort", "format")
	if e, ok := o["effort"]; ok {
		if p.c.Reasoning, err = readReasoningEffort(e, path+".effort"); err != nil {
			return err
		}
		if p.c.Reasoning.Effort == "max" {
			p.c.Reasoning.Effort = "xhigh"
		}
	}
	if f, ok := o["format"]; ok {
		return p.format(f, path+".format")
	}
	return nil
}

func (p *anthropicParser) format(v any, path string) error {
	o, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(o, path, p.l, "type", "schema")
	if o["type"] != "json_schema" {
		return cfail(path+".type", "expected json_schema")
	}
	schema, err := jobj(o["schema"], path+".schema")
	strict := true
	p.c.Format = &Format{Path: path, Type: "json_schema", Name: "output", Schema: schema, Strict: &strict}
	return err
}

func (p *anthropicParser) tools(v any) error {
	tools, err := jlist(v, "tools")
	if err != nil {
		return err
	}
	for i, tv := range tools {
		path := jpos("tools", i)
		o, err := jobj(tv, path)
		if err != nil {
			return err
		}
		typ, _ := o["type"].(string)
		var t Tool
		switch {
		case typ == "" || typ == "custom":
			t, err = p.functionTool(o, path)
		case strings.HasPrefix(typ, "web_search_"):
			t, err = p.webSearchTool(o, path)
		default:
			// bash, text_editor, code_execution, computer, web_fetch,
			// memory, ...: no OpenAI equivalent
			p.l.add(LossTool, path)
			continue
		}
		if err != nil {
			return err
		}
		p.c.Tools = append(p.c.Tools, t)
	}
	return nil
}

func (p *anthropicParser) functionTool(o jobject, path string) (Tool, error) {
	keepOther(o, path, p.l, "type", "name", "description", "input_schema", "strict", "cache_control")
	t := Tool{Path: path, Kind: ToolFunction}
	var err error
	if t.Name, err = jnonempty(o["name"], path+".name"); err != nil {
		return t, err
	}
	if err = readDescription(o, path, &t); err != nil {
		return t, err
	}
	if t.Schema, err = jobj(o["input_schema"], path+".input_schema"); err != nil {
		return t, err
	}
	t.Details = toolDetails(o, path, "strict", "cache_control")
	return t, nil
}

func (p *anthropicParser) webSearchTool(o jobject, path string) (Tool, error) {
	keepOther(o, path, p.l, append(anthropicSearchFields, "type", "name", "user_location", "cache_control")...)
	t := Tool{Path: path, Kind: ToolWebSearch, Details: toolDetails(o, path, append(anthropicSearchFields, "cache_control")...)}
	lv, ok := o["user_location"]
	if !ok {
		return t, nil
	}
	loc, err := jobj(lv, path+".user_location")
	if err != nil {
		return t, err
	}
	t.Location, err = readLocation(loc, path+".user_location", p.l, "type")
	return t, err
}

// toolDetails returns the named members of a tool definition as details.
func toolDetails(o jobject, path string, names ...string) []Param {
	var out []Param
	for _, k := range names {
		if v, ok := o[k]; ok {
			out = append(out, Param{Name: k, Path: path + "." + k, Value: v})
		}
	}
	return out
}

func (p *anthropicParser) toolChoice(v any) error {
	const path = "tool_choice"
	o, err := jobj(v, path)
	if err != nil {
		return err
	}
	keepOther(o, path, p.l, "type", "name", "disable_parallel_tool_use")
	if d, ok := o["disable_parallel_tool_use"]; ok {
		b, err := jbool(d, path+".disable_parallel_tool_use")
		if err != nil {
			return err
		}
		if b {
			p.c.param("parallel_tool_calls", path+".disable_parallel_tool_use", false)
		}
	}
	ch := &Choice{Path: path}
	switch o["type"] {
	case "auto", "none":
		ch.Mode = o["type"].(string)
	case "any":
		ch.Mode = "required"
	case "tool":
		ch.Mode = "tool"
		ch.Name, err = jnonempty(o["name"], path+".name")
	default:
		return cfail(path+".type", "expected auto, any, tool or none")
	}
	p.c.Choice = ch
	return err
}

func (p *anthropicParser) messages(v any) error {
	msgs, err := jlist(v, "messages")
	if err != nil {
		return err
	}
	for i, mv := range msgs {
		path := jpos("messages", i)
		msg, err := jobj(mv, path)
		if err != nil {
			return err
		}
		keepOther(msg, path, p.l, "role", "content")
		role, _ := msg["role"].(string)
		if role != RoleUser && role != RoleAssistant {
			return cfail(path+".role", "expected user or assistant")
		}
		parts, err := p.content(msg["content"], path+".content")
		if err != nil {
			return err
		}
		p.addMessage(role, path, parts)
	}
	return nil
}

// addMessage adds the parts of a message; each tool result becomes its own
// tool message, in order.
func (p *anthropicParser) addMessage(role, path string, parts []Part) {
	m := Message{Role: role, Path: path}
	for _, part := range parts {
		if part.Kind != PartToolResult {
			m.Parts = append(m.Parts, part)
			continue
		}
		if len(m.Parts) > 0 {
			p.c.Msgs = append(p.c.Msgs, m)
			m.Parts = nil
		}
		p.c.Msgs = append(p.c.Msgs, Message{Role: RoleTool, Path: part.Path, Parts: []Part{part}})
	}
	if len(m.Parts) > 0 {
		p.c.Msgs = append(p.c.Msgs, m)
	}
}

// content reads a string or content blocks.
func (p *anthropicParser) content(v any, path string) ([]Part, error) {
	s, list, isStr, err := textOrParts(v, path)
	if err != nil || isStr {
		return []Part{textPart(s, path)}, err
	}
	var parts []Part
	// thinking holds the reasoning history by the number of parts read
	// before it: the placer below only knows the parts Gemini has.
	thinking := map[int][]Part{}
	sigs := gts1Placer{codec: p.sig}
	for i, bv := range list {
		bp := jpos(path, i)
		o, err := jobj(bv, bp)
		if err != nil {
			return nil, err
		}
		if sigs.thinking(o, parts) {
			continue
		}
		part, ok, err := p.block(o, bp)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		if part.Kind == PartThinking {
			thinking[len(parts)] = append(thinking[len(parts)], part)
			continue
		}
		if cc, ok := o["cache_control"]; ok {
			part.Cache = &Param{Name: "cache_control", Path: bp + ".cache_control", Value: cc}
		}
		parts = append(parts, part)
		sigs.placed(parts)
	}
	sigs.end(parts)
	return interleave(parts, thinking), nil
}

// interleave puts the parts of before back where they stood: before[i]
// ahead of parts[i], before[len(parts)] at the end.
func interleave(parts []Part, before map[int][]Part) []Part {
	if len(before) == 0 {
		return parts
	}
	var out []Part
	for i, p := range parts {
		out = append(append(out, before[i]...), p)
	}
	return append(out, before[len(parts)]...)
}

// gts1Placer puts the gts1 signatures of empty thinking blocks on the
// parts around them (Part.gts1), as new-api does: Gemini has no part
// that carries a signature alone. An empty thinking block right after a text
// block is the carrier of that text's signature and goes back on it;
// otherwise the signature rides on the next part, or on the part before
// when the next one is signed or none follows.
type gts1Placer struct {
	codec   SignatureCodec
	pending string
}

// thinking takes an empty thinking block signed with a gts1 value (a
// signature carrier) and reports whether it did; such a block is no
// reasoning history to lose. A thinking block with text is reasoning
// history, dropped with its signature by block (CONVERT-MATRIX §3.2).
func (g *gts1Placer) thinking(o jobject, parts []Part) bool {
	sig, _ := o["signature"].(string)
	text, _ := o["thinking"].(string)
	if typ, _ := o["type"].(string); typ != "thinking" || text != "" || !g.wrapped(sig) {
		return false
	}
	if g.afterText(parts) {
		parts[len(parts)-1].GTS1 = sig
	} else {
		g.pending = sig
	}
	return true
}

// afterText reports whether the last part is an unsigned text part.
func (g *gts1Placer) afterText(parts []Part) bool {
	n := len(parts)
	return n > 0 && parts[n-1].Kind == PartText && parts[n-1].Text != "" && !g.signed(parts[n-1])
}

// placed puts a pending signature on the part just added, or on the one
// before it when that one is signed.
func (g *gts1Placer) placed(parts []Part) {
	if g.pending == "" {
		return
	}
	n := len(parts)
	switch {
	case !g.signed(parts[n-1]):
		parts[n-1].GTS1 = g.pending
	case n > 1 && !g.signed(parts[n-2]):
		parts[n-2].GTS1 = g.pending
	}
	g.pending = ""
}

// end puts a signature no part followed on the last part.
func (g *gts1Placer) end(parts []Part) {
	if n := len(parts); g.pending != "" && n > 0 && !g.signed(parts[n-1]) {
		parts[n-1].GTS1 = g.pending
	}
}

// wrapped reports a thinking signature that is a value of the codec, read
// or not, rather than one an upstream issued.
func (g *gts1Placer) wrapped(sig string) bool {
	_, state := unwrapThinking(g.codec, sig)
	return state != SigNone
}

// signed reports a part that has a gts1 signature: placed, or in its
// tool call id.
func (g *gts1Placer) signed(p Part) bool {
	if p.GTS1 != "" {
		return true
	}
	if p.Kind != PartToolCall {
		return false
	}
	_, state := unwrapToolID(g.codec, p.Call.ID)
	return state == SigOwn
}

// isServerToolBlock reports a history block of a server tool.
func isServerToolBlock(typ string) bool {
	return typ == "server_tool_use" || typ == "mcp_tool_use" || strings.HasSuffix(typ, "_tool_result")
}

// block reads one content block; ok is false for a block left out.
func (p *anthropicParser) block(o jobject, path string) (Part, bool, error) {
	typ, _ := o["type"].(string)
	part := Part{Path: path}
	var err error
	switch {
	case typ == "text":
		keepOther(o, path, p.l, "type", "text", "cache_control")
		part.Text, err = jstr(o["text"], path+".text")
	case typ == "image":
		keepOther(o, path, p.l, "type", "source", "cache_control")
		part.Kind = PartImage
		if err = p.imageSource(o["source"], path+".source", &part); err == nil && part.URL == "" {
			p.l.add(LossImage, path)
			return part, false, nil
		}
	case typ == "document":
		keepOther(o, path, p.l, "type", "source", "title", "cache_control")
		return p.document(o, path)
	case typ == "search_result":
		p.l.add(LossOther, path)
		part.Text = searchResultText(o)
	case typ == "tool_use":
		return p.toolUse(o, path)
	case typ == "tool_result":
		return p.toolResult(o, path)
	case typ == "thinking":
		text, _ := o["thinking"].(string)
		sig, _ := o["signature"].(string)
		return thinkingPart(path, text, sig), true, nil
	case typ == "redacted_thinking":
		part.Kind, part.Sealed, part.SealedBy = PartThinking, json.RawMessage(compactValue(o)), PlatformAnthropic
		return part, true, nil
	case isServerToolBlock(typ):
		p.l.add(LossTool, path)
		return part, false, nil
	default:
		p.l.add(LossOther, path)
		return part, false, nil
	}
	return part, true, err
}

// searchResultText renders a search_result block as text: title, source
// and the text of its content.
func searchResultText(o jobject) string {
	lines := []string{}
	for _, k := range []string{"title", "source"} {
		if s, ok := o[k].(string); ok && s != "" {
			lines = append(lines, s)
		}
	}
	list, _ := o["content"].([]any)
	for _, x := range list {
		if b, ok := x.(map[string]any); ok {
			if s, ok := b["text"].(string); ok {
				lines = append(lines, s)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// imageSource reads an image source into part.
func (p *anthropicParser) imageSource(v any, path string, part *Part) error {
	src, err := jobj(v, path)
	if err != nil {
		return err
	}
	part.URL, err = p.mediaRef(src, path)
	return err
}

// mediaRef reads a base64 or url source as a data URL or an http(s) URL.
// A file source ("" here) names an Anthropic file no other provider knows.
func (p *anthropicParser) mediaRef(src jobject, path string) (string, error) {
	switch src["type"] {
	case "base64":
		keepOther(src, path, p.l, "type", "media_type", "data")
		mime, err := jnonempty(src["media_type"], path+".media_type")
		if err != nil {
			return "", err
		}
		data, err := jnonempty(src["data"], path+".data")
		return dataURL(mime, data), err
	case "url":
		keepOther(src, path, p.l, "type", "url")
		return jnonempty(src["url"], path+".url")
	case "file":
		return "", nil
	}
	return "", cfail(path+".type", "expected base64, url or file")
}

// document reads a document block: a PDF or text source, a URL or a file.
func (p *anthropicParser) document(o jobject, path string) (Part, bool, error) {
	part := Part{Kind: PartFile, Path: path}
	if t, ok := o["title"]; ok {
		var err error
		if part.Filename, err = jstr(t, path+".title"); err != nil {
			return part, false, err
		}
	}
	sp := path + ".source"
	src, err := jobj(o["source"], sp)
	if err != nil {
		return part, false, err
	}
	switch src["type"] {
	case "base64", "url", "file":
		ref, err := p.mediaRef(src, sp)
		if err == nil && ref == "" {
			p.l.add(LossOther, path)
			return part, false, nil
		}
		if src["type"] == "base64" {
			part.Data = ref
		} else {
			// A URL document source is a PDF (Anthropic takes no other).
			part.URL, part.DeclaredType = ref, "application/pdf"
		}
		return part, true, err
	case "text":
		keepOther(src, sp, p.l, "type", "media_type", "data")
		part.Kind = PartText
		part.Text, err = jstr(src["data"], sp+".data")
		return part, true, err
	}
	// content sources and source types added later
	p.l.add(LossOther, path)
	return part, false, nil
}

func (p *anthropicParser) toolUse(o jobject, path string) (Part, bool, error) {
	keepOther(o, path, p.l, "type", "id", "name", "input", "cache_control")
	id, err := jnonempty(o["id"], path+".id")
	if err != nil {
		return Part{}, false, err
	}
	name, err := jnonempty(o["name"], path+".name")
	if err != nil {
		return Part{}, false, err
	}
	input, err := jobj(o["input"], path+".input")
	if err != nil {
		return Part{}, false, err
	}
	args, err := json.Marshal(input)
	return Part{Kind: PartToolCall, Path: path, Call: &Call{ID: id, Name: name, Kind: ToolFunction, Args: string(args)}}, true, err
}

func (p *anthropicParser) toolResult(o jobject, path string) (Part, bool, error) {
	keepOther(o, path, p.l, "type", "tool_use_id", "content", "is_error", "cache_control")
	r := &Result{}
	var err error
	if r.ID, err = jnonempty(o["tool_use_id"], path+".tool_use_id"); err != nil {
		return Part{}, false, err
	}
	if v, ok := o["content"]; ok {
		if r.Parts, err = p.content(v, path+".content"); err != nil {
			return Part{}, false, err
		}
	}
	if v, ok := o["is_error"]; ok {
		if r.IsError, err = jbool(v, path+".is_error"); err != nil {
			return Part{}, false, err
		}
		r.ErrorPath = path + ".is_error"
	}
	return Part{Kind: PartToolResult, Path: path, Result: r}, true, nil
}
