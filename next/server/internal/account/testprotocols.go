package account

import (
	"net/http"
	"slices"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
)

// testProtocolSet is the protocols a test of an account may use, each with
// the endpoint it is tested on (testEndpoint): those it serves natively,
// then those of its type's platforms it serves through a conversion, in the
// order of its type's platforms and their endpoints, without token-counting
// ones and those without an endpoint a test may use (CONTRACTS §122).
type testProtocolSet struct {
	protocols []string
	// endpoints are the endpoint each of protocols is tested on.
	endpoints map[string]core.EndpointTarget
	// cross are those of protocols the account's type does not declare.
	cross map[string]bool
	rules *core.ProtocolRules
}

// testProtocols is the set of account a; explicit when the request names
// the model.
func (s *Service) testProtocols(a *row, explicit bool) testProtocolSet {
	g := s.gen()
	b := a.protocolBinding(g)
	tp := testProtocolSet{rules: b.compile(), endpoints: map[string]core.EndpointTarget{}, cross: map[string]bool{}}
	if g == nil {
		return tp
	}
	bt, _ := s.accountType(a.PluginKey, a.Type)
	for _, sp := range b.servedProtocols(typeProtocols(g, bt, s.d.Converters)) {
		if core.CountTokensFamily(sp.Protocol) != "" {
			continue
		}
		// A converted protocol of a platform the type declares is the
		// plugin's to test too: it builds the test of a protocol itself,
		// the test does not go through the conversion.
		if t, ok := testEndpoint(g, bt, sp.Protocol, sp.cross(), explicit); ok {
			tp.protocols = append(tp.protocols, sp.Protocol)
			tp.endpoints[sp.Protocol], tp.cross[sp.Protocol] = t, sp.cross()
		}
	}
	return tp
}

// cross reports a protocol the account opens through a conversion
// (typeProtocol.cross): servedProtocols gives only those a Source (a stale
// entry, Source extra, is no served protocol).
func (sp ServedProtocol) cross() bool { return sp.Source != "" }

// testEndpoint is the endpoint a test of protocol uses on account type bt:
// the first of the protocol's platform the type declares (for a protocol
// it does not declare, cross, the first of the platform, which the type
// must declare) that a test may use (testable). One protocol may have
// several endpoints, each judged alone (CONTRACTS §156): openai.images is
// tested on image generations (explicit), never on edits; a Gemini type
// declaring only the stream endpoints is tested on one.
func testEndpoint(g core.Generation, bt core.AccountTypeBinding, protocol string, cross, explicit bool) (core.EndpointTarget, bool) {
	pb, ok := g.PlatformForProtocol(protocol)
	if !ok {
		return core.EndpointTarget{}, false
	}
	ap, declared := bt.Supports(pb.Platform.ID)
	if !declared {
		return core.EndpointTarget{}, false
	}
	for _, ep := range pb.Platform.Endpoints {
		if ep.Protocol == protocol && (cross || ap.SupportsEndpoint(ep.ID)) && testable(ep, explicit) {
			return core.EndpointTarget{Platform: ap, Definition: &pb.Platform, Endpoint: ep}, true
		}
	}
	return core.EndpointTarget{}, false
}

// testedEndpoint is the endpoint the test of protocol, as the plugin named
// it (its usage_protocol), went to: the one tp offered the protocol on,
// else, for one tp did not offer, the one testEndpoint finds for it on bt
// (explicit: the plugin already chose to test it); zero for none.
func (s *Service) testedEndpoint(bt core.AccountTypeBinding, tp testProtocolSet, protocol string) core.EndpointTarget {
	g := s.gen()
	if t, ok := tp.endpoints[protocol]; ok || protocol == "" || g == nil {
		return t
	}
	t, _ := testEndpoint(g, bt, protocol, !core.DeclaresProtocol(g, bt, protocol), true)
	return t
}

// testable reports an endpoint a test may use: not a WebSocket one, not
// one whose test is "never" and, unless the test is explicit (the request
// names the model), not one whose test is "explicit".
func testable(ep manifest.Endpoint, explicit bool) bool {
	return !ep.WebSocket() && ep.Test != manifest.EndpointTestNever && (explicit || ep.Test != manifest.EndpointTestExplicit)
}

// endpointsOf are the ids of the endpoints protocols are tested on
// (BuildTestRequestRequest.endpoints), one for each.
func (tp testProtocolSet) endpointsOf(protocols []string) []string {
	out := make([]string, len(protocols))
	for i, p := range protocols {
		out[i] = tp.endpoints[p].Endpoint.ID
	}
	return out
}

// of lists the protocols a test of client model model is offered, most
// preferred first (BuildTestRequestRequest.protocols): for a model, those
// the account's protocol binding serves it on, in the order of the
// model_protocols entry covering it when there is one.
func (tp testProtocolSet) of(model string) []string {
	if model == "" {
		return tp.protocols
	}
	var out []string
	for _, p := range tp.protocols {
		if _, serves := tp.rules.Serves(model, p, tp.cross[p]); serves {
			out = append(out, p)
		}
	}
	if order := tp.rules.ModelProtocols(model); order != nil {
		slices.SortStableFunc(out, func(x, y string) int { return slices.Index(order, x) - slices.Index(order, y) })
	}
	return out
}

// testModel is the model a test asks for: the caller's, else the first of
// models left with a protocol to test, else "" when there are no models
// (the plugin picks its default, CONTRACTS §15.9). testable is false when
// that model has no protocol to test, none of models has one, or there are
// no models and the account has no protocol a test may use: the test
// is refused, never sent with the plugin's default request (CONTRACTS §122.2).
func (tp testProtocolSet) testModel(requested string, models []string) (model string, testable bool) {
	if requested != "" {
		return requested, len(tp.of(requested)) > 0
	}
	for _, m := range models {
		if len(tp.of(m)) > 0 {
			return m, true
		}
	}
	return "", len(models) == 0 && len(tp.protocols) > 0
}

// errNoTestableProtocol refuses a test of a model the account serves on no
// protocol a test may use (CONTRACTS §122.2).
var errNoTestableProtocol = core.NewError(http.StatusBadRequest, "no_testable_protocol", "no protocol to test")
