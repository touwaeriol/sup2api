package account

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/platforms"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Protocol binding of an account (DESIGN-2026-11-17-PROTOCOL-BINDING,
// CONTRACTS §110): protocols lists the inbound protocols its type declares
// that the account serves (null = all of them), extra_protocols the ones the
// type does not declare that it serves through a conversion, and
// model_protocols the protocols a listed model is served on, which come
// before the two. The scheduler judges them through core.ProtocolRules.

// maxModelProtocols bounds the entries of an account's model_protocols.
const maxModelProtocols = 50

// How an account type serves a protocol (ServedProtocol.Via), in the order
// the protocols of a type are listed.
const (
	viaNative    = "native"    // the type declares it: an endpoint of its subset speaks it
	viaConverted = "converted" // the type does not declare it: converted
)

// Why an account serves a protocol its type does not declare
// (ServedProtocol.Source).
const (
	sourceExtra     = "extra"      // extra_protocols opens it
	sourceModelRule = "model_rule" // only model_protocols entries do
)

// typeProtocol is how an account type serves one inbound protocol.
type typeProtocol struct {
	protocol string
	// cross: the request reaches the type's accounts through a conversion
	// each opens, as the gateway's route says (typeRoute.cross,
	// core.CrossProtocol): the type does not declare the protocol, or for a
	// count_tokens protocol the generation protocol of its family.
	cross bool
	via   string
	grade string
	hops  []string
	// platform is the platform of the protocol; conv the conversion of a
	// converted one.
	platform string
	conv     core.Conversion
}

// nativeOnlyProtocols are the protocols of the generation the gateway never
// converts: those of a task submission endpoint. A WebSocket protocol
// converts: a turn of a type without a WebSocket upstream is served over
// HTTP (CONVERT-MATRIX §3.5).
func nativeOnlyProtocols(g core.Generation) map[string]bool {
	out := map[string]bool{}
	if g == nil {
		return out
	}
	for _, e := range g.Endpoints() {
		if e.Endpoint.TaskSubmit() {
			out[e.Endpoint.Protocol] = true
		}
	}
	return out
}

// typeProtocols lists the inbound protocols the gateway routes to the
// account type, each once: the native ones, then the converted ones of the
// platforms the type declares, then those of the other built-in platforms,
// then those of plugins' platforms, each in the order of servedEndpoints. The protocol of a task
// submission endpoint is listed only when the type serves it natively.
func typeProtocols(g core.Generation, b core.AccountTypeBinding, conv core.ProtocolConverters) []typeProtocol {
	if g == nil {
		return nil
	}
	nativeOnly := nativeOnlyProtocols(g)
	var out []typeProtocol
	place := map[string]int{}
	for _, v := range servedEndpoints(g, b, conv) {
		// An endpoint served by its form partner speaks a protocol the type
		// declares, listed by the partner's view.
		if nativeOnly[v.Protocol] && !v.Native || v.Kind == core.ConversionKindForm || findProtocol(out, v.Protocol) != nil {
			continue
		}
		tp := typeProtocol{protocol: v.Protocol, cross: v.cross, via: viaConverted, grade: v.Grade, hops: v.Via, platform: v.Platform, conv: v.conv}
		place[v.Protocol] = protocolPlace(b, v)
		if v.Native {
			tp.via = viaNative
		}
		out = append(out, tp)
	}
	slices.SortStableFunc(out, func(a, b typeProtocol) int { return place[a.protocol] - place[b.protocol] })
	return out
}

// protocolPlace orders the protocols of account type b by the endpoint
// view v they are listed by: 0 native, 1 converted on a platform the type
// declares, 2 converted on another built-in platform, 3 on a plugin's.
func protocolPlace(b core.AccountTypeBinding, v EndpointView) int {
	_, declared := b.Supports(v.Platform)
	switch {
	case v.Native:
		return 0
	case declared:
		return 1
	case platforms.IsBuiltin(v.Platform):
		return 2
	}
	return 3
}

// selectable reports a protocol an account of the type may list in
// extra_protocols: one the type serves through a conversion its accounts
// open (cross), a count_tokens protocol apart (it follows the generation
// protocol of its family).
func (tp typeProtocol) selectable() bool {
	return tp.cross && core.CountTokensFamily(tp.protocol) == ""
}

// findProtocol is the entry of protocol in served, nil when the account
// type does not serve it.
func findProtocol(served []typeProtocol, protocol string) *typeProtocol {
	if i := slices.IndexFunc(served, func(tp typeProtocol) bool { return tp.protocol == protocol }); i >= 0 {
		return &served[i]
	}
	return nil
}

// parseModelProtocols decodes a model_protocols column; never nil.
func parseModelProtocols(raw []byte) []core.ModelProtocolRule {
	return parseList[core.ModelProtocolRule](raw)
}

func modelProtocolsJSON(in []core.ModelProtocolRule) string { return listJSON(in) }

// protocolBinding is what decides the protocols an account serves: its
// model list (empty = all models), protocols (nil = all its type declares),
// extra_protocols, model_protocols and closed, the protocols its settings
// turn off.
type protocolBinding struct {
	models    []string
	protocols []string
	extra     []string
	rules     []core.ModelProtocolRule
	closed    []string
}

// BindingColumns are the columns of an account its protocol binding is made
// of. Of the settings only the protocol switches matter (switchSettings).
type BindingColumns struct {
	PluginKey      string        `gorm:"column:plugin_key"`
	Type           string        `gorm:"column:type"`
	Models         store.Strings `gorm:"column:models"`
	Protocols      store.Strings `gorm:"column:protocols"`
	ExtraProtocols store.Strings `gorm:"column:extra_protocols"`
	ModelProtocols []byte        `gorm:"column:model_protocols"`
	Settings       []byte        `gorm:"column:settings"`
}

// switchSettings selects the settings of accounts a that hold a protocol
// switch, NULL for an account that set none: its argument is
// switchFields(g), g the generation the rows are bound with.
const switchSettings = `(SELECT jsonb_object_agg(f, a.settings->f) FROM unnest(?::text[]) f WHERE a.settings->f IS NOT NULL)`

func switchFields(g core.Generation) store.Strings {
	return store.Strings(core.ProtocolSwitchFields(g))
}

// binding is the protocol binding of the account under generation g, whose
// account type declares the protocols its settings turn off (nil g: none).
// Every binding of a saved account is built here.
func (c BindingColumns) binding(g core.Generation) protocolBinding {
	b := protocolBinding{models: c.Models, protocols: c.Protocols, extra: c.ExtraProtocols, rules: parseModelProtocols(c.ModelProtocols)}
	if g != nil {
		if bt, ok := g.AccountType(c.PluginKey, c.Type); ok {
			b.closed = bt.SwitchedOff(c.Settings)
		}
	}
	return b
}

func (a *row) protocolBinding(g core.Generation) protocolBinding {
	return BindingColumns{PluginKey: a.PluginKey, Type: a.Type, Models: a.Models, Protocols: a.Protocols,
		ExtraProtocols: a.ExtraProtocols, ModelProtocols: a.ModelProtocols, Settings: a.Settings}.binding(g)
}

// savedBinding is what the administrator bound a saved account to, none for
// nil (a create): the lists a request edits, without the switched off
// protocols, which are no part of them.
func (a *row) savedBinding() protocolBinding {
	if a == nil {
		return protocolBinding{}
	}
	return a.protocolBinding(nil)
}

// compile is the binding as the scheduler judges it; nil when the account
// has none of protocols, extra_protocols, model_protocols and closed.
func (b protocolBinding) compile() *core.ProtocolRules {
	return core.NewProtocolRules(b.protocols, b.extra, b.rules).Close(b.closed...)
}

// setsProtocols reports a request carrying protocols, extra_protocols or
// model_protocols.
func (in *input) setsProtocols() bool {
	return in.Protocols.Set || in.ExtraProtocols != nil || in.ModelProtocols != nil
}

// typeServing is what an account type serves, as the protocol binding of
// its accounts is checked against: the protocols the gateway routes to it,
// and those of the generation it never converts.
type typeServing struct {
	protocols  []typeProtocol
	nativeOnly map[string]bool
}

func (s *Service) typeServing(b core.AccountTypeBinding) typeServing {
	g := s.gen()
	return typeServing{protocols: typeProtocols(g, b, s.d.Converters), nativeOnly: nativeOnlyProtocols(g)}
}

// checkProtocols validates and normalizes the protocol binding fields of the
// request against what the account type serves. cur is the saved account an
// update leaves the absent field of, nil on create.
func (in *input) checkProtocols(ctx context.Context, ts typeServing, cur *row) []core.FieldError {
	if !in.setsProtocols() {
		return nil
	}
	served, saved := ts.protocols, cur.savedBinding()
	b := saved
	var fe []core.FieldError
	if in.ExtraProtocols != nil {
		extra, errs := normalizeExtraProtocols(ctx, *in.ExtraProtocols, ts, saved.extra)
		fe = append(fe, errs...)
		in.ExtraProtocols, b.extra = &extra, extra
	}
	if in.Protocols.Set {
		if in.Protocols.Valid {
			var errs []core.FieldError
			in.Protocols.V, errs = normalizeProtocols(ctx, in.Protocols.V, served)
			fe = append(fe, errs...)
		}
		b.protocols = in.Protocols.V
	}
	in.settleDeclaredExtras(ts, saved, &b)
	if in.ModelProtocols != nil {
		rules, errs := normalizeModelProtocols(ctx, *in.ModelProtocols, served)
		fe = append(fe, errs...)
		in.ModelProtocols, b.rules = &rules, rules
	}
	if len(fe) == 0 && b.servesNothing(served) {
		fe = append(fe, noProtocolError(ctx))
	}
	return fe
}

// noProtocolError refuses a binding that serves no protocol.
func noProtocolError(ctx context.Context) core.FieldError {
	return core.FieldError{Field: "protocols", Code: "no_protocol", Message: t(ctx,
		"the account serves no protocol: open one its type declares, an extra protocol, or a conversion for a model (to stop the account, turn scheduling off)",
		"账号没有开放任何协议：请开放一个原生协议、勾选一个额外开放协议，或为模型开启协议转换（要停用账号请关闭调度）")}
}

// servesNothing reports a binding that closes every protocol the type
// declares without opening one it does not, for the account or for a model.
func (b protocolBinding) servesNothing(served []typeProtocol) bool {
	if b.protocols == nil || len(b.protocols) > 0 || len(b.extra) > 0 {
		return false
	}
	for _, r := range b.rules {
		for _, p := range r.Protocols {
			if tp := findProtocol(served, p); tp != nil && tp.cross {
				return false
			}
		}
	}
	return true
}

// bindableProtocol returns the field error of a protocol an account cannot
// be bound to, nil for one it can: a protocol the account type serves that
// is not a count_tokens protocol (those follow the generation protocol of
// their family) and, with declaredOnly, is one the type declares.
func bindableProtocol(ctx context.Context, field, protocol string, served []typeProtocol, declaredOnly bool) *core.FieldError {
	tp := findProtocol(served, protocol)
	switch {
	case core.CountTokensFamily(protocol) != "":
		return &core.FieldError{Field: field, Code: "invalid", Message: t(ctx,
			"a count_tokens protocol is not listed: it follows the generation protocol of its family",
			"count_tokens 协议不单独列出：它跟随同族的生成协议")}
	case tp == nil:
		return &core.FieldError{Field: field, Code: "unsupported", Message: t(ctx,
			"the account type does not serve this protocol", "该账号类型不能服务此协议")}
	case declaredOnly && tp.cross:
		// Declared is static (core.CrossProtocol): a WebSocket protocol the
		// type declares stays bindable while its plugin cannot dial it and
		// the gateway serves it through the HTTP bridge (CONTRACTS §157.5).
		return &core.FieldError{Field: field, Code: "cross_platform", Message: t(ctx,
			"a protocol the account type does not declare is opened in extra_protocols, or per model in model_protocols",
			"账号类型没有声明的协议要在“额外开放协议”里勾选，或在“模型的协议限定”里按模型开启")}
	}
	return nil
}

// normalizeProtocolList trims the protocols at field, drops blank and
// repeated ones and checks each with check; never nil.
func normalizeProtocolList(field string, in []string, check func(field, protocol string) *core.FieldError) ([]string, []core.FieldError) {
	var fe []core.FieldError
	out := make([]string, 0, len(in))
	for i, p := range in {
		p = strings.TrimSpace(p)
		if p == "" || slices.Contains(out, p) {
			continue
		}
		if e := check(field+"["+strconv.Itoa(i)+"]", p); e != nil {
			fe = append(fe, *e)
			continue
		}
		out = append(out, p)
	}
	return out, fe
}

// normalizeBindable is normalizeProtocolList checking with bindableProtocol.
func normalizeBindable(ctx context.Context, field string, in []string, served []typeProtocol, declaredOnly bool) ([]string, []core.FieldError) {
	return normalizeProtocolList(field, in, func(field, protocol string) *core.FieldError {
		return bindableProtocol(ctx, field, protocol, served, declaredOnly)
	})
}

// normalizeProtocols checks an account's protocols: each one a protocol the
// type declares.
func normalizeProtocols(ctx context.Context, in []string, served []typeProtocol) ([]string, []core.FieldError) {
	return normalizeBindable(ctx, "protocols", in, served, true)
}

// declares reports a protocol the type declares (core.CrossProtocol: by the
// manifests, whether the type serves it as it is at this moment or not).
func (ts typeServing) declares(protocol string) bool {
	tp := findProtocol(ts.protocols, protocol)
	return tp != nil && !tp.cross
}

// settleDeclaredExtras applies rule one (CONTRACTS §157.8) to the binding b
// a protocol request leaves the account with: the saved extra protocols
// the type has come to declare since they were opened as conversions.
//   - b.protocols nil (every own protocol open, M1): they stay in
//     extra_protocols, carried over though the request leaves them out (the
//     console does not show them), so a plugin going back to not declaring
//     them leaves the account served through the conversion again.
//   - b.protocols an explicit list kept from the saved account (M2): they
//     move into protocols, where the console shows them ticked and the
//     administrator can close them; they are never carried over again.
//   - b.protocols an explicit list replacing the saved nil (the
//     administrator chose them, having seen every own protocol open): they
//     leave extra_protocols, and protocols is as chosen.
//
// Rule two (core.ProtocolRules) still opens them for an account never saved
// since.
func (in *input) settleDeclaredExtras(ts typeServing, saved protocolBinding, b *protocolBinding) {
	var moved []string
	for _, p := range saved.extra {
		if ts.declares(p) {
			moved = append(moved, p)
		}
	}
	if len(moved) == 0 {
		return
	}
	extra := slices.DeleteFunc(slices.Clone(b.extra), func(p string) bool { return slices.Contains(moved, p) })
	switch {
	case b.protocols == nil:
		extra = append(extra, moved...)
	case saved.protocols != nil:
		protocols := slices.Clone(b.protocols)
		for _, p := range moved {
			if !slices.Contains(protocols, p) {
				protocols = append(protocols, p)
			}
		}
		b.protocols = protocols
		in.Protocols = httpapi.Nullable[[]string]{Set: true, Valid: true, V: protocols}
	}
	b.extra = extra
	in.ExtraProtocols = &extra
}

// normalizeExtraProtocols checks an account's extra_protocols: each one a
// protocol the type serves through a conversion its accounts open
// (typeProtocol.selectable), never one it declares (opened in protocols).
// One of saved, the account's saved extra protocols, is kept though no
// conversion serves it now: its converter may be back later, and the
// administrator changing another field is not made to drop it. So is one
// the type has come to declare since it was saved; settleDeclaredExtras
// decides where it goes (rule one, CONTRACTS §157.8).
func normalizeExtraProtocols(ctx context.Context, in []string, ts typeServing, saved []string) ([]string, []core.FieldError) {
	declared := ts.declares
	out, fe := normalizeProtocolList("extra_protocols", in, func(field, protocol string) *core.FieldError {
		tp := findProtocol(ts.protocols, protocol)
		switch {
		case core.CountTokensFamily(protocol) != "" || ts.nativeOnly[protocol]:
			return &core.FieldError{Field: field, Code: "invalid", Message: t(ctx,
				"a count_tokens or task protocol is never served through a conversion",
				"count_tokens 和任务协议不经转换提供")}
		case declared(protocol) && !slices.Contains(saved, protocol):
			return &core.FieldError{Field: field, Code: "native", Message: t(ctx,
				"the account type declares this protocol: it is opened in protocols",
				"这是该账号类型的原生协议，在“开放协议”里设置")}
		case tp == nil && !slices.Contains(saved, protocol):
			return &core.FieldError{Field: field, Code: "unsupported", Message: t(ctx,
				"no conversion serves this protocol with the account type", "当前没有转换器能让该账号类型服务此协议")}
		}
		return nil
	})
	return out, fe
}

// normalizeModelProtocols checks an account's model_protocols: at most
// maxModelProtocols entries of at most maxModels models, a model in one
// entry only, core.OtherModels alone in its entry, and in every entry at
// least one protocol the type serves, natively or converted.
func normalizeModelProtocols(ctx context.Context, in []core.ModelProtocolRule, served []typeProtocol) ([]core.ModelProtocolRule, []core.FieldError) {
	var fe []core.FieldError
	add := func(field, code, en, zh string) {
		fe = append(fe, core.FieldError{Field: field, Code: code, Message: t(ctx, en, zh)})
	}
	out := make([]core.ModelProtocolRule, 0, len(in))
	entries := entryModels{other: core.OtherModels, owner: map[string]int{},
		invalid:   [2]string{"not a complete model id (the only wildcard is * alone, for the other models)", "不是完整的模型 ID（通配只有单独的 *，表示其余模型）"},
		duplicate: [2]string{"the model is already in another entry", "该模型已在另一条里"}}
	for i, r := range in {
		field := "model_protocols[" + strconv.Itoa(i) + "]"
		models, refused := entries.of(ctx, field, i, r.Models)
		fe = append(fe, refused...)
		switch {
		case len(models) == 0 && len(refused) == 0:
			add(field+".models", "required", "choose at least one model", "至少选择一个模型")
		case len(models) > 1 && slices.Contains(models, core.OtherModels):
			add(field+".models", "invalid", "* (the other models) must be alone in its entry", "*（其余模型）只能单独成条")
		case len(models) > maxModels:
			add(field+".models", "too_many", "at most 500 models per entry", "每条最多 500 个模型")
		}
		protocols, errs := normalizeBindable(ctx, field+".protocols", r.Protocols, served, false)
		fe = append(fe, errs...)
		if len(protocols) == 0 && len(errs) == 0 {
			add(field+".protocols", "required", "choose at least one protocol", "至少选择一个协议")
		}
		out = append(out, core.ModelProtocolRule{Models: models, Protocols: protocols})
	}
	if len(out) > maxModelProtocols {
		add("model_protocols", "too_many", "at most 50 entries", "最多 50 条")
	}
	return out, fe
}

// ServedProtocol is an inbound protocol an account serves now (GET
// /accounts/:id): how its type serves the protocol and for which models.
type ServedProtocol struct {
	Protocol string `json:"protocol"`
	// Via is native (the type declares the protocol) or converted.
	Via string `json:"via"`
	// Source says, for a converted protocol, what opens it: "extra" when
	// extra_protocols does for the models no model_protocols entry covers,
	// "model_rule" when only entries do.
	Source string `json:"source,omitempty"`
	// OverriddenModels counts, for a protocol in extra_protocols, the
	// models of the account an entry of model_protocols keeps off it.
	OverriddenModels int `json:"overridden_models"`
	// Stale marks a protocol of extra_protocols no conversion serves with
	// the account's type now: it is kept, and served again once one does.
	Stale bool `json:"stale"`
	// InboundProvider and OutboundProvider are who provides the two sides
	// of a converted protocol's conversion ("core" or a plugin's key).
	InboundProvider  string `json:"inbound_provider,omitempty"`
	OutboundProvider string `json:"outbound_provider,omitempty"`
	// Grade and Hops are those of the type's endpoint (EndpointView): native,
	// the conversion's grade or local; the protocols passed through.
	Grade string   `json:"grade"`
	Hops  []string `json:"hops,omitempty"`
	// Models are the models served on the protocol, sorted; null = every
	// model model_protocols does not bind to other protocols.
	Models []string `json:"models"`
}

// servedProtocols lists what an account with the binding serves of the
// protocols its type serves, in their order; never nil. Every model is
// judged by the compiled rules, as the scheduler judges it.
func (b protocolBinding) servedProtocols(served []typeProtocol) []ServedProtocol {
	out := []ServedProtocol{}
	rules := b.compile()
	named, others := b.boundModels()
	otherRule := slices.ContainsFunc(b.rules, func(r core.ModelProtocolRule) bool { return slices.Contains(r.Models, core.OtherModels) })
	for _, tp := range served {
		models, ok := modelsOn(rules, tp, named, others)
		if !ok {
			continue
		}
		sp := ServedProtocol{Protocol: tp.protocol, Via: tp.via, Grade: tp.grade, Hops: tp.hops, Models: models,
			InboundProvider: tp.conv.Inbound.Provider, OutboundProvider: tp.conv.Outbound.Provider}
		if tp.cross {
			sp.Source = sourceModelRule
			if models == nil && !otherRule {
				sp.Source = sourceExtra
			}
		}
		if slices.Contains(b.extra, tp.protocol) {
			sp.OverriddenModels = b.overridden(rules, tp, named)
		}
		out = append(out, sp)
	}
	return out
}

// overridden counts the models of the account an entry of model_protocols
// keeps off a protocol of extra_protocols: those of named, and with a model
// list also the unnamed ones when the OtherModels entry leaves it out
// (without a list they cannot be counted).
func (b protocolBinding) overridden(rules *core.ProtocolRules, tp typeProtocol, named []string) int {
	n := 0
	for _, m := range named {
		if _, serves := rules.Serves(m, tp.protocol, tp.cross); !serves {
			n++
		}
	}
	if _, serves := rules.ServesOthers(tp.protocol, tp.cross); !serves {
		n += len(b.models) - countIn(b.models, named)
	}
	return n
}

// countIn counts the values of list that are in set.
func countIn(list, set []string) int {
	n := 0
	for _, v := range list {
		if slices.Contains(set, v) {
			n++
		}
	}
	return n
}

// staleProtocols lists the extra protocols of the binding no conversion
// serves with the account's type now, in their order.
func (b protocolBinding) staleProtocols(served []typeProtocol) []ServedProtocol {
	var out []ServedProtocol
	for _, p := range b.extra {
		if findProtocol(served, p) == nil {
			out = append(out, ServedProtocol{Protocol: p, Via: viaConverted, Source: sourceExtra, Stale: true, Models: []string{}})
		}
	}
	return out
}

// boundModels splits the models of the account (its model list, empty = all
// models) by how model_protocols reaches them: named are those a rule lists
// by name, sorted; others reports that it has models no rule names.
func (b protocolBinding) boundModels() (named []string, others bool) {
	listed := map[string]bool{}
	for _, r := range b.rules {
		for _, m := range r.Models {
			if m == core.OtherModels || listed[m] {
				continue
			}
			listed[m] = true
			if len(b.models) == 0 || slices.Contains(b.models, m) {
				named = append(named, m)
			}
		}
	}
	slices.Sort(named)
	others = len(b.models) == 0 || slices.ContainsFunc(b.models, func(m string) bool { return !listed[m] })
	return named, others
}

// modelsOn returns the models an account serves on a protocol of its type:
// nil when it serves on it the models no rule names (others, from
// boundModels), else those of named it serves on it; false when it serves
// none.
func modelsOn(rules *core.ProtocolRules, tp typeProtocol, named []string, others bool) (models []string, ok bool) {
	if _, serves := rules.ServesOthers(tp.protocol, tp.cross); others && serves {
		return nil, true
	}
	for _, m := range named {
		if _, serves := rules.Serves(m, tp.protocol, tp.cross); serves {
			models = append(models, m)
		}
	}
	return models, len(models) > 0
}

var _ core.GroupProtocols = (*Service)(nil)

// accountProtocolsView lists the protocols account a serves now (none when
// its type is not registered), followed by the extra protocols nothing
// serves now (stale).
func (s *Service) accountProtocolsView(a *row) []ServedProtocol {
	g := s.gen()
	bt, _ := s.accountType(a.PluginKey, a.Type)
	b, served := a.protocolBinding(g), typeProtocols(g, bt, s.d.Converters)
	return append(b.servedProtocols(served), b.staleProtocols(served)...)
}

// GroupServedProtocols implements core.GroupProtocols: per group, the
// protocols its live accounts serve for at least one model, each with the
// number of accounts serving it. One read covers all the groups.
func (s *Service) GroupServedProtocols(ctx context.Context, groupIDs []int64) (map[int64][]core.GroupServedProtocol, error) {
	out := make(map[int64][]core.GroupServedProtocol, len(groupIDs))
	for _, id := range groupIDs {
		out[id] = []core.GroupServedProtocol{}
	}
	g := s.gen()
	if g == nil || len(groupIDs) == 0 {
		return out, nil
	}
	var members []struct {
		GroupID int64 `gorm:"column:group_id"`
		BindingColumns
	}
	if err := store.G(ctx, s.d.DB.Gorm).Table("accounts a").
		Select("ag.group_id, a.plugin_key, a.type, a.models, a.protocols, a.extra_protocols, NULLIF(a.model_protocols, '[]'::jsonb) AS model_protocols, "+switchSettings+" AS settings", switchFields(g)).
		Joins("JOIN account_groups ag ON ag.account_id = a.id").
		Where("ag.group_id = ANY(?) AND a.deleted_at IS NULL", store.Int64s(groupIDs)).Scan(&members).Error; err != nil {
		return nil, err
	}
	types := map[core.AccountTypeKey][]typeProtocol{}
	counts := map[int64]map[string]int{}
	for _, m := range members {
		k := core.AccountTypeKey{PluginKey: m.PluginKey, Type: m.Type}
		served, ok := types[k]
		if !ok {
			if bt, found := g.AccountType(m.PluginKey, m.Type); found {
				served = typeProtocols(g, bt, s.d.Converters)
			}
			types[k] = served
		}
		if counts[m.GroupID] == nil {
			counts[m.GroupID] = map[string]int{}
		}
		for _, sp := range m.binding(g).servedProtocols(served) {
			counts[m.GroupID][sp.Protocol]++
		}
	}
	endpoints := g.Endpoints()
	for id, c := range counts {
		for _, e := range endpoints {
			if n, ok := c[e.Endpoint.Protocol]; ok {
				out[id] = append(out[id], core.GroupServedProtocol{Protocol: e.Endpoint.Protocol, Accounts: n})
				delete(c, e.Endpoint.Protocol) // a protocol two endpoints speak is listed once
			}
		}
	}
	return out, nil
}
