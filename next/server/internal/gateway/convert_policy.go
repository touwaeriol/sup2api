package gateway

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/gateway/convert"
)

// Lazy conversion and loss policies (CONVERT-MATRIX §2.4, CONTRACTS §88).
// A converting route converts the request the first time pick considers an
// account of its type; the account's effective loss policy then admits or
// refuses the losses. A refused account is skipped like one of a type that
// cannot serve the request: it takes no slot, counts no attempt and
// triggers no failover. When every candidate is refused the request ends
// with 400 unsupported_conversion.

// Caps of usage_logs.conversion (CONVERT-MATRIX §7).
const (
	maxTracePaths     = 40
	maxTracePathBytes = 160
	maxTraceRejected  = 5
)

// conversionState is the request's side of the conversions.
type conversionState struct {
	opts *convert.Options
	// rejected are the account types that refused the request, for the
	// trace; refusal is the first reason a converting route could not serve
	// it, returned when no account could.
	rejected []core.ConversionRejection
	refusal  string
	// broken: the refusal is a plugin converter's own failure
	// (convert.ConverterError), not the request's fault.
	broken bool
	// served is the route of the last attempt and policy the effective loss
	// policy of its account.
	served *typeRoute
	policy string
	// replyLost are the losses of the reply the gateway converted through
	// the IR itself (irReply); a transition converter reports its own.
	replyLost []convert.Loss
	gts1      gts1State
}

// preparedConversion is the request converted for one route and one
// upstream model, once per body version: a conversion may depend on the
// model the account maps the request to (convert.Options.UpstreamModel).
type preparedConversion struct {
	version uint64
	// conv is the converter bound to the request, body the converted
	// request; set when it converts.
	conv convert.Converter
	body []byte
	// err: the request does not convert, the type cannot serve it.
	err    error
	losses []convert.Loss // request losses
	// verdicts caches the policies judged so far: the loss refusing the
	// policy, nil when the policy admits the request.
	verdicts map[string]*convert.Loss
}

// usable reports whether ref can still be tried: its type has a route and,
// when converting, the request converts to the route's protocol and the
// account's loss policy accepts the losses.
func (c *call) usable(ctx context.Context, ref *core.AccountRef) bool {
	rt := c.route(ref)
	if rt == nil {
		return false
	}
	if rt.conv == nil || rt.countFallback && ref.ProtocolRules.Closed(rt.upstream) {
		return true
	}
	// A count falls back to the local estimate (typeRoute.countFallback);
	// the refusal is still recorded for the trace.
	return c.convertsFor(ctx, rt, ref) || rt.countFallback
}

// convertsFor reports whether the request converts for a converting route
// and the model ref maps it to, and ref's loss policy admits the losses.
func (c *call) convertsFor(ctx context.Context, rt *typeRoute, ref *core.AccountRef) bool {
	return c.prepareRoute(ctx, rt, ref) && c.admits(rt, c.lossPolicy(ref))
}

// routed reports whether ref has a route not already known to be unable to
// serve the request, without converting anything.
func (c *call) routed(ref *core.AccountRef) bool {
	rt := c.route(ref)
	if rt == nil {
		return false
	}
	p := rt.conversions[c.conversionKey(ref.MapModel(c.model), c.signatureOptions(rt, ref))]
	return p == nil || p.version != c.bodyVersion || p.err == nil || rt.countFallback
}

// lossPolicy is the effective conversion loss policy of ref in the
// request's group.
func (c *call) lossPolicy(ref *core.AccountRef) string {
	return core.EffectiveLossPolicy(ref.ConversionLossPolicy, c.principal.Group.ConversionLossPolicy)
}

// prepareRoute converts the request for a converting route and the model
// ref maps it to, unless already done for the current body and that model,
// and makes that conversion the route's (rt.prepared, rt.conv, rt.body). It
// reports whether the request converts.
func (c *call) prepareRoute(ctx context.Context, rt *typeRoute, ref *core.AccountRef) bool {
	if rt.unbound == nil {
		rt.unbound = rt.conv
	}
	model := ref.MapModel(c.model)
	sig := c.signatureOptions(rt, ref)
	key := c.conversionKey(model, sig)
	p := rt.conversions[key]
	if p == nil || p.version != c.bodyVersion {
		p = c.convertRoute(ctx, rt, model, sig)
		if rt.conversions == nil {
			rt.conversions = map[string]*preparedConversion{}
		}
		// A hook replaced the body: the other models' conversions are of
		// the old one and would only hold its (inlined media) bytes.
		maps.DeleteFunc(rt.conversions, func(_ string, q *preparedConversion) bool { return q.version != c.bodyVersion })
		rt.conversions[key] = p
	}
	rt.prepared, rt.conv, rt.body = p, p.conv, p.body
	switch {
	case p.err != nil:
		rt.conv = rt.unbound
	case sig.binding != "":
		rt.conv = convert.BindSignatures(p.conv, sig.binding)
	}
	return p.err == nil
}

// convertRoute converts the request for a converting route and an upstream
// model.
func (c *call) convertRoute(ctx context.Context, rt *typeRoute, model string, sig signatureOptions) *preparedConversion {
	p := &preparedConversion{version: c.bodyVersion}
	opt := c.convertOptions(ctx)
	opt.AdaptModel, opt.UpstreamModel, opt.UpstreamEndpoint = rt.adaptModel, model, rt.endpoint
	opt.ConversionOptions = rt.binding.Type.ConversionOptions[c.ep.Protocol]
	opt.SignatureBinding, opt.NoSignatureReplay = sig.binding, sig.noReplay
	opt.SessionKey = c.sessionValue(ctx)
	bound, body, err := rt.unbound.Prepare(c.bodyFor(ctx, rt), opt)
	if err == nil && (bound == nil || bound.From() != rt.unbound.From() || bound.To() != rt.unbound.To()) {
		err = fmt.Errorf("converter %s -> %s returned a different pair", rt.unbound.From(), rt.unbound.To())
	}
	if err != nil {
		p.err = err
		c.refuseConversion(ctx, rt, err)
		return p
	}
	p.conv, p.body, p.losses = bound, body, convert.Losses(bound)
	if len(p.losses) > 0 && slog.Default().Enabled(ctx, slog.LevelDebug) {
		slog.DebugContext(ctx, "gateway: request conversion dropped fields", "from", c.ep.Protocol, "to", rt.upstream,
			"fields", lossStrings(p.losses))
	}
	return p
}

// convertOptions are the request facts every conversion of the request
// shares, built once; prepareRoute adds the route's and account's own
// (AdaptModel, UpstreamModel).
func (c *call) convertOptions(ctx context.Context) convert.Options {
	if c.conversion.opts == nil {
		c.conversion.opts = &convert.Options{Ctx: ctx, Model: c.model, Fetch: c.mediaFetcher(),
			ClaudeDefaultMaxTokens: c.gw.ClaudeMaxTokens.maxTokens, ClientEndpoint: c.ep.ID,
			InputEstimate: streamInputEstimate}
		if c.c != nil && c.c.Request != nil {
			c.conversion.opts.Headers = c.c.Request.Header
		}
	}
	return *c.conversion.opts
}

// admits judges the route's request losses under policy: allow admits
// everything, safe refuses a tool loss, strict any loss.
func (c *call) admits(rt *typeRoute, policy string) bool {
	p := rt.prepared
	loss, judged := p.verdicts[policy]
	if judged {
		return loss == nil
	}
	loss = refusingLoss(p.losses, policy)
	if p.verdicts == nil {
		p.verdicts = map[string]*convert.Loss{}
	}
	p.verdicts[policy] = loss
	if loss != nil {
		path := loss.Path
		c.refuse(rt, core.ConversionRejection{Policy: policy, Category: string(loss.Category), Path: path},
			fmt.Sprintf("%s would be lost (%s, policy %s)", path, loss.Category, policy))
	}
	return loss == nil
}

// refusingLoss is the first loss policy refuses, nil when it admits them.
func refusingLoss(losses []convert.Loss, policy string) *convert.Loss {
	for i := range losses {
		if policy == core.LossPolicyStrict || policy == core.LossPolicySafe && losses[i].Category == convert.LossTool {
			return &losses[i]
		}
	}
	return nil
}

// refuseConversion records a request the route cannot convert. A
// RequestError is the request's fault (it cannot be expressed); anything
// else is the converter's and is logged as such, but either way the type
// cannot serve the request and the error is the reason given.
func (c *call) refuseConversion(ctx context.Context, rt *typeRoute, err error) {
	level := slog.LevelInfo
	if !errors.As(err, new(*convert.RequestError)) {
		level = slog.LevelWarn
	}
	slog.Log(ctx, level, "gateway: request conversion failed", "from", c.ep.Protocol, "to", rt.upstream, "err", err)
	if c.conversion.refusal == "" {
		c.conversion.broken = errors.As(err, new(*convert.ConverterError))
	}
	c.refuse(rt, core.ConversionRejection{Error: err.Error()}, err.Error())
}

// refuse records a refusal of the route for the trace and keeps the first
// reason for the client.
func (c *call) refuse(rt *typeRoute, rej core.ConversionRejection, reason string) {
	if c.conversion.refusal == "" {
		c.conversion.refusal = "request cannot be converted to " + rt.upstream + ": " + reason
	}
	if len(c.conversion.rejected) >= maxTraceRejected {
		return
	}
	rej.Type = rt.binding.Plugin.Key + "/" + rt.binding.Type.ID
	rej.Path = truncateUTF8(rej.Path, maxTracePathBytes)
	rej.Error = truncateUTF8(rej.Error, maxTracePathBytes)
	c.conversion.rejected = append(c.conversion.rejected, rej)
}

// codeConverterFailed is the error code of a request no account could take
// because a plugin's converter failed on it (CONTRACTS §150.4).
const codeConverterFailed = "converter_failed"

// unsupportedConversion is the answer to a request no account could take
// because of its conversion; nil when nothing was refused. A request the
// conversion cannot express is the client's (400); a plugin converter that
// failed is not (502).
func (c *call) unsupportedConversion() *gwError {
	if c.conversion.refusal == "" {
		return nil
	}
	if c.conversion.broken {
		// The converter failed, not the request: nothing the client can
		// fix (design #25 §C.4).
		return &gwError{Status: http.StatusBadGateway, Code: codeConverterFailed, Message: c.conversion.refusal,
			RecordType: errTypeInternal}
	}
	return &gwError{Status: http.StatusBadRequest, Code: "unsupported_conversion", Message: c.conversion.refusal,
		RecordType: errTypeInvalidRequest}
}

// serveRoute notes the route and account of an attempt for the trace.
func (c *call) serveRoute(rt *typeRoute, ref *core.AccountRef) {
	c.conversion.served, c.conversion.policy = rt, c.lossPolicy(ref)
}

// conversionTrace is usage_logs.conversion: nil for a native request no
// type refused.
func (c *call) conversionTrace() *core.ConversionTrace {
	s := &c.conversion
	rt := s.served
	converted := rt != nil && rt.grade != convert.GradeNative
	if !converted && len(s.rejected) == 0 {
		return nil
	}
	t := &core.ConversionTrace{V: 1, Rejected: s.rejected}
	if rt == nil {
		return t
	}
	t.Grade = rt.grade.String()
	if !converted {
		return t
	}
	t.Hops = rt.hops
	if rt.form {
		t.Kind = core.ConversionKindForm
	}
	if rt.inbound.Provider != "" {
		t.Inbound, t.Outbound = &rt.inbound, &rt.outbound
	}
	if !rt.local {
		t.Policy = s.policy
	}
	for i, l := range append(convert.Losses(rt.conv), sortedLosses(s.replyLost)...) {
		if i >= maxTracePaths {
			t.Omitted++
			continue
		}
		dst := &t.Lost
		if strings.HasPrefix(l.Path, "response.") {
			dst = &t.ResponseLost
		}
		if *dst == nil {
			*dst = map[string][]string{}
		}
		cat := string(l.Category)
		(*dst)[cat] = append((*dst)[cat], truncateUTF8(l.Path, maxTracePathBytes))
	}
	return t
}

// sortedLosses are losses ordered by path and category, without duplicates.
func sortedLosses(list []convert.Loss) []convert.Loss {
	out := slices.Clone(list)
	slices.SortFunc(out, func(a, b convert.Loss) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Category, b.Category))
	})
	return slices.Compact(out)
}

func lossStrings(losses []convert.Loss) []string {
	out := make([]string, len(losses))
	for i, l := range losses {
		out[i] = l.String()
	}
	return out
}
