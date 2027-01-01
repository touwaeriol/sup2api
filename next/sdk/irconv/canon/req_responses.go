package canon

import (
	"encoding/json"
	"slices"
	"strings"
)

// ---------------------------------------------------------------- parse

// responsesParser reads an OpenAI responses request into a Request.
type responsesParser struct {
	c *Request
	l *losses
}

// responsesImpossible are members whose meaning depends on state the
// upstream of another protocol does not have.
var responsesImpossible = map[string]string{
	"previous_response_id": "a stored previous response cannot be converted",
	"conversation":         "a stored conversation cannot be converted",
	"prompt":               "a stored prompt template cannot be converted",
}

func parseResponsesRequest(req ParseInput, l *losses) (*Request, error) {
	in, err := decodeJObject(req.Body, "request")
	if err != nil {
		return nil, err
	}
	p := &responsesParser{c: &Request{Platform: PlatformOpenAI, LastIsTurn: true}, l: l}
	for _, k := range members(in) {
		if err := p.member(k, in[k]); err != nil {
			return nil, err
		}
	}
	if p.c.Model == "" {
		return nil, cfail("model", "expected nonempty string")
	}
	if len(p.c.Msgs) == 0 {
		return nil, cfail("input", "at least one input item is required")
	}
	return p.c, nil
}

func (p *responsesParser) member(k string, v any) (err error) {
	c := p.c
	if reason, ok := responsesImpossible[k]; ok {
		return cfail(k, reason)
	}
	switch k {
	case "model":
		c.Model, err = jnonempty(v, k)
	case "input":
		err = p.input(v)
	case "instructions":
		var s string
		if s, err = jstr(v, k); err == nil && s != "" {
			c.System = []Part{textPart(s, k)}
		}
	case "max_output_tokens":
		err = c.maxTokensParam(k, v)
	case "stream":
		c.Stream, err = jbool(v, k)
	case "temperature", "top_p", "top_logprobs":
		err = c.numberParam(k, k, v)
	case "user", "safety_identifier", "service_tier", "prompt_cache_key", "prompt_cache_retention":
		err = c.stringParam(k, k, v)
	case "prompt_cache_options", "moderation", "metadata":
		if _, err = jobj(v, k); err == nil {
			c.param(k, k, v)
		}
	case "stream_options":
		err = p.streamOptions(v)
	case "parallel_tool_calls":
		err = c.boolParam(k, k, v)
	case "store":
		// Storing is the responses default and the conversion keeps no
		// state: neither value changes the reply.
		_, err = jbool(v, k)
	case "background":
		if b, e := jbool(v, k); e != nil || b {
			err = cfail(k, "background responses cannot be converted")
		}
	case "truncation":
		if v != "disabled" {
			p.l.add(LossOther, k)
		}
	case "include":
		// Only a Responses upstream takes it.
		if !isEmpty(v) {
			c.param(k, k, v)
		}
	case "reasoning":
		err = p.reasoning(v)
	case "text":
		err = p.text(v)
	case "tools":
		err = p.tools(v)
	case "tool_choice":
		c.Choice, err = readToolChoice(v, k, p.l, false)
	default:
		// max_tool_calls, members added later
		p.l.add(LossOther, k)
	}
	return err
}

func (p *responsesParser) streamOptions(v any) error {
	o, err := jobj(v, "stream_options")
	if err != nil {
		return err
	}
	keepOther(o, "stream_options", p.l, "include_obfuscation")
	return p.c.obfuscationParam(o)
}

func (p *responsesParser) reasoning(v any) error {
	o, err := jobj(v, "reasoning")
	if err != nil {
		return err
	}
	keepOther(o, "reasoning", p.l, "effort", "summary", "generate_summary")
	if e, ok := o["effort"]; ok {
		if p.c.Reasoning, err = readReasoningEffort(e, "reasoning.effort"); err != nil {
			return err
		}
	}
	for _, k := range []string{"summary", "generate_summary"} {
		if s, ok := o[k]; ok {
			if err := p.c.stringParam("reasoning_summary", "reasoning."+k, s); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *responsesParser) text(v any) error {
	o, err := jobj(v, "text")
	if err != nil {
		return err
	}
	keepOther(o, "text", p.l, "format", "verbosity")
	if x, ok := o["verbosity"]; ok {
		if err := p.c.stringParam("verbosity", "text.verbosity", x); err != nil {
			return err
		}
	}
	fv, ok := o["format"]
	if !ok {
		return nil
	}
	const path = "text.format"
	f, err := jobj(fv, path)
	if err != nil {
		return err
	}
	p.c.Format = &Format{Path: path}
	switch f["type"] {
	case "text", "json_object":
		keepOther(f, path, p.l, "type")
		p.c.Format.Type = f["type"].(string)
		return nil
	case "json_schema":
		p.c.Format.Type = "json_schema"
		return readSchemaFormat(f, path, p.l, p.c.Format)
	}
	return cfail(path+".type", "expected text, json_object or json_schema")
}

func (p *responsesParser) tools(v any) error {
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
		var t Tool
		switch typ, _ := o["type"].(string); {
		case typ == ToolFunction:
			t, err = readFunctionTool(o, path, p.l, "type")
		case typ == ToolCustom:
			t, err = readCustomTool(o, path, p.l, false, "type")
		case strings.HasPrefix(typ, "web_search"):
			t, err = p.webSearchTool(o, path)
		default:
			// file_search, code_interpreter, computer, mcp,
			// image_generation, shell, ...: hosted tools no target runs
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

func (p *responsesParser) webSearchTool(o jobject, path string) (Tool, error) {
	keepOther(o, path, p.l, "type", "search_context_size", "user_location", "filters")
	t := Tool{Path: path, Kind: ToolWebSearch, Details: toolDetails(o, path, "search_context_size")}
	if fv, ok := o["filters"]; ok {
		f, err := jobj(fv, path+".filters")
		if err != nil {
			return t, err
		}
		keepOther(f, path+".filters", p.l, "allowed_domains")
		t.Details = append(t.Details, toolDetails(f, path+".filters", "allowed_domains")...)
	}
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

func (p *responsesParser) input(v any) error {
	if s, ok := v.(string); ok {
		p.c.Msgs = []Message{{Role: RoleUser, Path: "input", Parts: []Part{textPart(s, "input")}}}
		return nil
	}
	items, err := jlist(v, "input")
	if err != nil {
		return cfail("input", "expected string or input items")
	}
	for i, iv := range items {
		path := jpos("input", i)
		item, err := jobj(iv, path)
		if err != nil {
			return err
		}
		m, err := p.item(item, path)
		if err != nil {
			return err
		}
		if m != nil {
			p.c.Msgs = append(p.c.Msgs, *m)
		}
	}
	return nil
}

// item reads one input item; nil for an item left out.
func (p *responsesParser) item(item jobject, path string) (*Message, error) {
	typ, _ := item["type"].(string)
	if typ == "" {
		typ = "message"
	}
	switch typ {
	case "message":
		return p.message(item, path)
	case "function_call", "custom_tool_call":
		part, err := p.call(item, typ, path)
		return &Message{Role: RoleAssistant, Path: path, Parts: []Part{part}}, err
	case "function_call_output", "custom_tool_call_output":
		part, err := p.callOutput(item, path)
		return &Message{Role: RoleTool, Path: path, Parts: []Part{part}}, err
	case "reasoning":
		return &Message{Role: RoleAssistant, Path: path, Parts: []Part{reasoningItem(item, path)}}, nil
	case "item_reference":
		return nil, cfail(path, "a stored item cannot be converted")
	default:
		p.l.add(responsesItemLoss(typ), path)
	}
	return nil, nil
}

// reasoningItem reads a reasoning item as a thinking part: its summary and
// content texts, and the item itself as sealed reasoning when it carries
// encrypted_content (only the upstream that issued it reads that).
func reasoningItem(item jobject, path string) Part {
	part := thinkingPart(path, "", "")
	var texts []string
	for _, k := range []string{"summary", "content"} {
		list, _ := item[k].([]any)
		for _, x := range list {
			if o, _ := x.(jobject); o != nil {
				if s, _ := o["text"].(string); s != "" {
					texts = append(texts, s)
				}
			}
		}
	}
	part.Text = strings.Join(texts, "\n\n")
	if s, _ := item["encrypted_content"].(string); s != "" {
		part.Sealed, part.SealedBy = json.RawMessage(compactValue(item)), PlatformOpenAI
	}
	return part
}

// responsesItemLoss classifies an input item no target carries: the calls
// and results of hosted tools are tool history.
func responsesItemLoss(typ string) LossCategory {
	if strings.HasSuffix(typ, "_call") || strings.HasSuffix(typ, "_output") || strings.HasPrefix(typ, "mcp_") {
		return LossTool
	}
	return LossOther
}

func (p *responsesParser) message(item jobject, path string) (*Message, error) {
	keepOther(item, path, p.l, "type", "role", "content", "id", "status")
	role, err := jnonempty(item["role"], path+".role")
	if err != nil {
		return nil, err
	}
	switch role {
	case RoleUser, RoleAssistant, RoleSystem, RoleDeveloper:
	default:
		return nil, cfail(path+".role", "role is not converted")
	}
	parts, err := p.content(item["content"], path+".content")
	return &Message{Role: role, Path: path, Parts: parts}, err
}

// content reads a message content or a tool output: a string or parts.
func (p *responsesParser) content(v any, path string) ([]Part, error) {
	s, list, isStr, err := textOrParts(v, path)
	if err != nil || isStr {
		return []Part{textPart(s, path)}, err
	}
	parts := []Part{}
	for i, pv := range list {
		pp := jpos(path, i)
		o, err := jobj(pv, pp)
		if err != nil {
			return nil, err
		}
		part, ok, err := p.part(o, pp)
		if err != nil {
			return nil, err
		}
		if ok {
			parts = append(parts, part)
		}
	}
	return parts, nil
}

// part reads one content part; ok is false for a part left out.
func (p *responsesParser) part(o jobject, path string) (Part, bool, error) {
	part := Part{Path: path}
	var err error
	switch o["type"] {
	case "input_text", "output_text":
		keepOther(o, path, p.l, "type", "text", "prompt_cache_breakpoint", "annotations", "logprobs")
		if a, ok := o["annotations"]; ok && !isEmpty(a) {
			p.l.add(LossOther, path+".annotations")
		}
		part.Text, err = jstr(o["text"], path+".text")
	case "refusal":
		keepOther(o, path, p.l, "type", "refusal")
		part.Kind = PartRefusal
		part.Text, err = jstr(o["refusal"], path+".refusal")
	case "input_image":
		keepOther(o, path, p.l, "type", "image_url", "file_id", "detail", "prompt_cache_breakpoint")
		part.Kind = PartImage
		err = optStrings(o, path, map[string]*string{"image_url": &part.URL, "file_id": &part.FileID})
		if d, ok := o["detail"]; ok {
			part.Detail = readImageDetail(d, path+".detail", p.l)
		}
		if err == nil && part.URL == "" && part.FileID == "" {
			err = cfail(path, "image_url or file_id is required")
		}
	case "input_file":
		keepOther(o, path, p.l, "type", "file_data", "file_id", "file_url", "filename", "prompt_cache_breakpoint")
		part.Kind = PartFile
		err = optStrings(o, path, map[string]*string{"file_data": &part.Data, "file_id": &part.FileID,
			"file_url": &part.URL, "filename": &part.Filename})
		if err == nil && part.URL == "" && part.FileID == "" && part.Data == "" {
			err = cfail(path, "file_data, file_id or file_url is required")
		}
	default:
		// input_audio and part types added later
		p.l.add(LossOther, path)
		return part, false, nil
	}
	if b, ok := o["prompt_cache_breakpoint"]; ok {
		part.Cache = &Param{Name: "prompt_cache_breakpoint", Path: path + ".prompt_cache_breakpoint", Value: b}
	}
	return part, true, err
}

func (p *responsesParser) call(item jobject, typ, path string) (Part, error) {
	field, kind := "arguments", ToolFunction
	if typ == "custom_tool_call" {
		field, kind = "input", ToolCustom
	}
	keepOther(item, path, p.l, "type", "id", "status", "call_id", "name", field)
	call := &Call{Kind: kind}
	var err error
	if call.ID, err = jnonempty(item["call_id"], path+".call_id"); err != nil {
		return Part{}, err
	}
	if call.Name, err = jnonempty(item["name"], path+".name"); err != nil {
		return Part{}, err
	}
	call.Args, err = jstr(item[field], path+"."+field)
	return Part{Kind: PartToolCall, Path: path, Call: call}, err
}

func (p *responsesParser) callOutput(item jobject, path string) (Part, error) {
	keepOther(item, path, p.l, "type", "id", "status", "call_id", "output")
	r := &Result{}
	var err error
	if r.ID, err = jnonempty(item["call_id"], path+".call_id"); err != nil {
		return Part{}, err
	}
	r.Parts, err = p.content(item["output"], path+".output")
	return Part{Kind: PartToolResult, Path: path, Result: r}, err
}

// ---------------------------------------------------------------- build

// responsesMinOutput is the smallest max_output_tokens responses accepts.
const responsesMinOutput = 16

// responsesBuilder writes a Request as an OpenAI responses request.
type responsesBuilder struct {
	c     *Request
	l     *losses
	input []any
	// callKinds are the kinds of the calls written, by id.
	callKinds map[string]string
}

func buildResponsesRequest(c *Request, _ buildOpts, l *losses) (any, error) {
	b := &responsesBuilder{c: c, l: l, input: []any{}, callKinds: map[string]string{}}
	// The conversion keeps no state upstream (CONVERT-MATRIX §9.1).
	out := jobject{"model": c.Model, "store": false}
	if p, ok := c.take("store"); ok {
		// A chat client's store: true has the same meaning upstream.
		out["store"] = p.Value
	}
	if c.Stream {
		out["stream"] = true
	}
	if c.MaxTokens > 0 {
		out["max_output_tokens"] = max(c.MaxTokens, responsesMinOutput)
		if c.MaxTokens < responsesMinOutput {
			l.add(LossOther, c.MaxPath)
		}
	}
	b.params(out)
	b.tools(out)
	for _, m := range b.system(out) {
		b.message(m)
	}
	out["input"] = b.input
	return out, nil
}

// system writes the system prompt and returns the messages left for input.
// The system prompt and the system and developer messages before the
// conversation, text only, become instructions (joined by a blank line;
// instructions have no cache marks). With text.format json_object they
// stay input messages instead: the upstream looks for the word "json" in
// the input messages only, not in instructions, while chat and the other
// protocols accept it in the system prompt (decision of 2026-11-19).
func (b *responsesBuilder) system(out jobject) []Message {
	c, msgs := b.c, b.c.Msgs
	if f := c.Format; f != nil && f.Type == "json_object" {
		if len(c.System) > 0 {
			b.message(Message{Role: RoleDeveloper, Parts: c.System})
		}
		if needsJSONWord(c) {
			b.message(Message{Role: RoleDeveloper, Parts: []Part{{Kind: PartText, Text: jsonWordNote}}})
		}
		return msgs
	}
	var instructions []string
	if len(c.System) > 0 {
		b.dropCacheMarks(c.System)
		instructions = append(instructions, texts(c.System, "\n\n"))
	}
	for len(msgs) > 0 && msgs[0].isSystem() && !slices.ContainsFunc(msgs[0].Parts, func(p Part) bool { return p.Kind != PartText }) {
		b.dropCacheMarks(msgs[0].Parts)
		instructions = append(instructions, texts(msgs[0].Parts, ""))
		msgs = msgs[1:]
	}
	if len(instructions) > 0 {
		out["instructions"] = strings.Join(instructions, "\n\n")
	}
	return msgs
}

func (b *responsesBuilder) dropCacheMarks(parts []Part) {
	for _, p := range parts {
		if p.Cache != nil {
			b.l.add(LossOther, p.Cache.Path)
		}
	}
}

func (b *responsesBuilder) params(out jobject) {
	c := b.c
	takeOpenAIParams(c, out, append(openAIShared, "top_logprobs")...)
	if _, ok := out["parallel_tool_calls"]; !ok && c.Reply.LegacyFunctions {
		// Legacy function calling answers with one call (as for Anthropic).
		out["parallel_tool_calls"] = false
	}
	if p, ok := c.take("include_obfuscation"); ok && c.Stream {
		out["stream_options"] = jobject{"include_obfuscation": p.Value}
	}
	text := jobject{}
	if p, ok := c.take("verbosity"); ok {
		text["verbosity"] = p.Value
	}
	if f := openAIFormat(c, b.l); f != nil {
		text["format"] = f
	}
	if len(text) > 0 {
		out["text"] = text
	}
	if r := c.Reasoning; r != nil {
		reasoning := jobject{"effort": r.Effort}
		if r.Effort != "none" && !c.Reply.ReasoningUnrequested {
			// Thinking is visible to the client: ask for summaries.
			reasoning["summary"] = "auto"
		}
		c.takeDisplay(reasoning["summary"] != nil)
		out["reasoning"] = reasoning
	}
}

func (b *responsesBuilder) tools(out jobject) {
	var tools []any
	for _, t := range b.c.Tools {
		o := jobject{"type": t.Kind}
		if t.Kind == ToolWebSearch {
			b.webSearch(t, o)
			tools = append(tools, o)
			continue
		}
		o["name"] = t.Name
		if t.Description != "" {
			o["description"] = t.Description
		}
		if t.Kind == ToolFunction {
			// Responses function tools are strict by default, chat and
			// Anthropic ones are not.
			o["strict"] = false
			o["parameters"] = t.Schema
			if t.Schema == nil {
				o["parameters"] = jobject{"type": "object", "properties": jobject{}}
			}
		}
		for _, d := range t.Details {
			if d.Name == "strict" || (d.Name == "format" && t.Kind == ToolCustom) {
				o[d.Name] = d.Value
			} else {
				b.l.add(LossOther, d.Path)
			}
		}
		tools = append(tools, o)
	}
	if len(tools) > 0 {
		out["tools"] = tools
	}
	if ch := b.c.Choice; ch != nil && (len(tools) > 0 || ch.Mode == "none" || ch.Mode == "auto") {
		out["tool_choice"] = writeToolChoice(b.c, ch, false)
	} else if ch != nil {
		b.l.add(LossTool, ch.Path)
	}
}

func (b *responsesBuilder) webSearch(t Tool, o jobject) {
	for _, d := range t.Details {
		switch d.Name {
		case "search_context_size":
			o[d.Name] = d.Value
		case "allowed_domains":
			o["filters"] = jobject{"allowed_domains": d.Value}
		default:
			b.l.add(LossOther, d.Path)
		}
	}
	if len(t.Location) > 0 {
		o["user_location"] = locationFields(jobject{"type": "approximate"}, t.Location)
	}
}

// message writes one message as input items; an assistant message's text
// and calls become a message item and call items in order.
func (b *responsesBuilder) message(m Message) {
	if m.Role == RoleTool {
		b.callOutput(m.Parts[0])
		return
	}
	role := m.Role
	if m.isSystem() {
		// A system message in the conversation is a developer message of
		// Responses (developer is the newer name of the same role).
		role = RoleDeveloper
	}
	var content []any
	flush := func() {
		if len(content) > 0 {
			b.input = append(b.input, jobject{"type": "message", "role": role, "content": content})
			content = nil
		}
	}
	for _, p := range m.Parts {
		if p.Kind == PartToolCall {
			flush()
			b.input = append(b.input, b.call(p))
			continue
		}
		if o := b.part(p, m.Role == RoleAssistant); o != nil {
			content = append(content, o)
		}
	}
	flush()
}

func (b *responsesBuilder) call(p Part) jobject {
	call := p.Call
	b.callKinds[call.ID] = call.Kind
	if call.Kind == ToolCustom {
		return jobject{"type": "custom_tool_call", "call_id": call.ID, "name": call.Name, "input": call.Args}
	}
	return jobject{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": openAIArgs(call.Args, p.Path, b.l)}
}

// callOutput writes a tool result; is_error is lost.
func (b *responsesBuilder) callOutput(p Part) {
	r := p.Result
	if r.IsError && r.ErrorPath != "" {
		// (a result the normalize rules made up has no path: no loss)
		b.l.add(LossOther, r.ErrorPath)
	}
	typ := "function_call_output"
	if b.callKinds[r.ID] == ToolCustom {
		typ = "custom_tool_call_output"
	}
	var output any = ""
	switch {
	case len(r.Parts) == 1 && onlyText(r.Parts):
		output = r.Parts[0].Text
	case len(r.Parts) > 0:
		list := []any{}
		for _, part := range r.Parts {
			if o := b.part(part, false); o != nil {
				list = append(list, o)
			}
		}
		output = list
	}
	b.input = append(b.input, jobject{"type": typ, "call_id": r.ID, "output": output})
}

// part writes one content part, nil when it is left out. Assistant text
// is output_text.
func (b *responsesBuilder) part(p Part, assistant bool) jobject {
	media := p.Kind == PartImage || p.Kind == PartFile
	if media && assistant || p.Kind == PartImage && !openAIImage(p.URL) || audioFile(p) {
		// An assistant message holds output text and refusals only,
		// OpenAI takes four image types, and Responses takes no audio.
		b.l.add(partLossCategory(p), p.Path)
		return nil
	}
	var o jobject
	switch p.Kind {
	case PartText:
		o = jobject{"type": "input_text", "text": p.Text}
		if assistant {
			o = jobject{"type": "output_text", "text": p.Text, "annotations": []any{}}
		}
	case PartRefusal:
		o = jobject{"type": "refusal", "refusal": p.Text}
	case PartImage:
		o = jobject{"type": "input_image", "detail": "auto"}
		if p.Detail != nil {
			o["detail"] = p.Detail.Value
		}
		setNonEmpty(o, map[string]string{"image_url": p.URL, "file_id": p.FileID})
	case PartFile:
		o = jobject{"type": "input_file"}
		setNonEmpty(o, map[string]string{"file_data": p.Data, "file_id": p.FileID, "file_url": p.URL, "filename": p.Filename})
	default:
		b.l.add(partLossCategory(p), p.Path)
		return nil
	}
	switch {
	case p.Cache == nil:
	case p.Cache.Name == "prompt_cache_breakpoint" && !assistant:
		o[p.Cache.Name] = p.Cache.Value
	default:
		b.l.add(LossOther, p.Cache.Path)
	}
	return o
}

// setNonEmpty sets the non-empty values of kv in o.
func setNonEmpty(o jobject, kv map[string]string) {
	for k, v := range kv {
		if v != "" {
			o[k] = v
		}
	}
}
