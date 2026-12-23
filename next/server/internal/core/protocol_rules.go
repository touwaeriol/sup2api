package core

import (
	"context"
	"slices"
)

// OtherModels is the models entry of the ModelProtocolRule covering every
// model no other rule of the account lists.
const OtherModels = "*"

// ModelProtocolRule is one entry of an account's model_protocols: its
// (client) models are served on its inbound protocols only, whether the
// account type declares those or they are reached through a conversion. Models holds complete model ids, or OtherModels
// alone.
type ModelProtocolRule struct {
	Models    []string `json:"models"`
	Protocols []string `json:"protocols"`
}

// ProtocolRules is the protocol binding of an account compiled for the
// scheduler: which inbound protocols it serves, and for which models. It is
// built once per snapshot, never changed afterwards and shared by every copy
// of the AccountRef holding it; nil is an account without a binding.
type ProtocolRules struct {
	// own are the protocols the account type declares that the account
	// serves; all of them unless restricted.
	own        []string
	restricted bool
	// extra are the protocols the type does not declare that the account
	// serves through a conversion, for the models no rule covers.
	extra []string
	// models are the protocols of each model a rule lists; other those of
	// the OtherModels rule, when listed has one.
	models map[string][]string
	other  []string
	listed bool
	// closed are protocols explicitly closed by an account setting even when
	// their family generation protocol is open (e.g. "anthropic.count_tokens"
	// when settings.count_tokens is false).
	closed []string
}

// NewProtocolRules compiles an account's protocols (nil = every protocol
// its type declares), extra_protocols and model_protocols; nil when it has
// none of them.
func NewProtocolRules(protocols, extra []string, rules []ModelProtocolRule) *ProtocolRules {
	if protocols == nil && len(extra) == 0 && len(rules) == 0 {
		return nil
	}
	r := &ProtocolRules{own: protocols, restricted: protocols != nil, extra: extra}
	n := 0
	for _, rule := range rules {
		n += len(rule.Models)
	}
	if n > 0 {
		r.models = make(map[string][]string, n)
	}
	for _, rule := range rules {
		for _, m := range rule.Models {
			if m == OtherModels {
				r.other, r.listed = rule.Protocols, true
				continue
			}
			r.models[m] = rule.Protocols
		}
	}
	return r
}

// Close returns a copy of r with protocols explicitly closed, even when their
// family generation protocol is open. With no protocols given, r is returned
// unchanged (including nil).
func (r *ProtocolRules) Close(protocols ...string) *ProtocolRules {
	if len(protocols) == 0 {
		return r
	}
	var cp ProtocolRules
	if r != nil {
		cp = *r
	}
	cp.closed = append(slices.Clone(cp.closed), protocols...)
	return &cp
}

// Closed reports whether protocol was explicitly closed via Close.
func (r *ProtocolRules) Closed(protocol string) bool {
	return r != nil && slices.Contains(r.closed, protocol)
}

// Serves reports whether the account serves the (client) model on the
// inbound protocol, else the reason the scheduler skips it for. cross says
// the request reaches the account through a conversion: its type does not
// declare the protocol. In order:
//
//   - a model a rule lists (by name, else under OtherModels) is served on
//     the rule's protocols only (SchedModelProtocolClosed): a rule comes
//     before the account's extra protocols, which do not reach its models;
//   - a model no rule lists is converted on the account's extra protocols
//     only (SchedConversionNotEnabled);
//   - a protocol the type declares must be one the account serves
//     (SchedProtocolClosed), in its protocols or, opened as a conversion
//     before the type declared it, its extra protocols.
//
// A count_tokens protocol is judged as the generation protocol of its
// family. Serves does not allocate.
func (r *ProtocolRules) Serves(model, protocol string, cross bool) (reason string, ok bool) {
	if r != nil {
		if rule, named := r.models[model]; named {
			return r.serves(rule, true, protocol, cross)
		}
	}
	return r.ServesOthers(protocol, cross)
}

// ServesOthers is Serves for the models no rule lists by name: those of the
// OtherModels rule, or of no rule at all. It is how a view of what the
// account serves (served_protocols) asks about them without naming one.
func (r *ProtocolRules) ServesOthers(protocol string, cross bool) (reason string, ok bool) {
	switch {
	case r != nil:
		return r.serves(r.other, r.listed, protocol, cross)
	case cross:
		return SchedConversionNotEnabled, false
	}
	return "", true
}

// ModelProtocols is the protocols of the rule covering the (client) model,
// by name else under OtherModels, in the order the rule lists them; nil
// when no rule covers it. The console's account test prefers them in this
// order (CONTRACTS §122).
func (r *ProtocolRules) ModelProtocols(model string) []string {
	if r == nil {
		return nil
	}
	if rule, named := r.models[model]; named {
		return rule
	}
	return r.other
}

// serves judges protocol for a model whose rule is rule; listed is false for
// a model without one.
func (r *ProtocolRules) serves(rule []string, listed bool, protocol string, cross bool) (reason string, ok bool) {
	if slices.Contains(r.closed, protocol) {
		return SchedProtocolClosed, false
	}
	if family := CountTokensFamily(protocol); family != "" {
		protocol = family
	}
	switch {
	case listed && !slices.Contains(rule, protocol):
		return SchedModelProtocolClosed, false
	case !listed && cross && !slices.Contains(r.extra, protocol):
		return SchedConversionNotEnabled, false
	case !cross && r.restricted && !slices.Contains(r.own, protocol) && !slices.Contains(r.extra, protocol):
		// A protocol the type declares that the account's extra protocols
		// list is open too: it was opened as a conversion before the type
		// declared it (CONTRACTS §157.8).
		return SchedProtocolClosed, false
	}
	return "", true
}

// GroupServedProtocol is an inbound protocol the accounts of a group serve,
// with how many of them do.
type GroupServedProtocol struct {
	Protocol string `json:"protocol"`
	Accounts int    `json:"accounts"`
}

// GroupProtocols (owner: account) reports what the accounts of groups
// serve, for the group's page and the caller's groups (GET /me/groups).
type GroupProtocols interface {
	// GroupServedProtocols lists, for each of the groups, the inbound
	// protocols its live accounts serve for at least one model, in the
	// order the generation lists their endpoints. Every group asked is in
	// the map, never with a nil list.
	GroupServedProtocols(ctx context.Context, groupIDs []int64) (map[int64][]GroupServedProtocol, error)
}
