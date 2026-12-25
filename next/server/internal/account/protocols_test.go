package account

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/testutil"
)

// bindingConverters are the conversions of protocolGen: chat, messages
// and the WebSocket protocol (its turns over HTTP) are converted to
// responses.
type bindingConverters struct{}

func (bindingConverters) Conversion(client, upstream string) (core.Conversion, bool) {
	ok := upstream == "openai.responses" &&
		(client == "openai.chat" || client == "anthropic.messages" || client == "openai.responses_ws")
	return fairConversion(client, upstream, ok)
}

// protocolGen is testGen with the openai platform as the core declares it
// (chat, embeddings, responses and the responses WebSocket), and two types
// of a codex plugin, which builds upstream WebSocket requests: chatgpt
// serving only the responses endpoint of openai, and full serving all of
// them.
func protocolGen() (g *fakeGen, chatgpt, full core.AccountTypeBinding) {
	g = testGen(&fakePlatform{})
	for i := range g.plats {
		if g.plats[i].Platform.ID != "openai" {
			continue
		}
		eps := []manifest.Endpoint{
			ep("POST", "/v1/chat/completions", "openai.chat", "usage"),
			ep("POST", "/v1/embeddings", "openai.embeddings", "usage"),
			ep("POST", "/v1/responses", "openai.responses", "usage"),
			ep("GET", "/v1/responses", "openai.responses_ws", "usage"),
		}
		for j, id := range []string{"chat_completions", "embeddings", "responses", "responses_websocket"} {
			eps[j].ID = id
		}
		eps[3].Kind = manifest.EndpointKindWebSocket
		g.plats[i].Platform.Endpoints = eps
	}
	codex := core.PluginInfo{Key: "codex", Manifest: &manifest.Manifest{Capabilities: []manifest.Capability{{ID: manifest.CapPlatformWebSocket}}}}
	chatgpt = core.AccountTypeBinding{Plugin: codex, Type: manifest.AccountType{ID: "chatgpt",
		Platforms: []manifest.AccountPlatform{{Platform: "openai", Answer: manifest.AnswerPassthrough, Endpoints: []string{"responses"}}}}}
	full = core.AccountTypeBinding{Plugin: codex, Type: manifest.AccountType{ID: "full",
		Platforms: []manifest.AccountPlatform{{Platform: "openai", Answer: manifest.AnswerPassthrough}}}}
	g.plugins = append(g.plugins, codex)
	g.types = append(g.types, chatgpt, full)
	return g, chatgpt, full
}

// protocolList renders type protocols as "protocol via grade", those not
// reached through a conversion (typeProtocol.cross) marked with a leading
// "+".
func protocolList(served []typeProtocol) string {
	var s []string
	for _, tp := range served {
		own := ""
		if !tp.cross {
			own = "+"
		}
		s = append(s, own+tp.protocol+" "+tp.via+" "+tp.grade)
	}
	return strings.Join(s, "; ")
}

func TestTypeProtocols(t *testing.T) {
	g, chatgpt, full := protocolGen()
	// The subset type: responses natively, chat converted on its own
	// platform, messages (and its count_tokens, estimated locally) on
	// another. Embeddings convert to nothing; the WebSocket converts: its
	// turns reach the type over HTTP.
	want := "+openai.responses native native; openai.chat converted fair; openai.responses_ws converted fair; " +
		"anthropic.messages converted fair; anthropic.count_tokens converted local"
	require.Equal(t, want, protocolList(typeProtocols(g, chatgpt, bindingConverters{})))
	served := typeProtocols(g, chatgpt, bindingConverters{})
	require.Equal(t, []string{"openai.chat", "openai.responses"}, findProtocol(served, "openai.chat").hops)
	require.Equal(t, []string{"openai.responses_ws", "openai.responses"}, findProtocol(served, "openai.responses_ws").hops)

	want = "+openai.chat native native; +openai.embeddings native native; +openai.responses_ws native native; +openai.responses native native; " +
		"anthropic.messages converted fair; anthropic.count_tokens converted local"
	require.Equal(t, want, protocolList(typeProtocols(g, full, bindingConverters{})))
	// A type declaring the WebSocket endpoint without a plugin building
	// upstream WebSocket requests serves it as if it did not declare it:
	// converted, its turns over HTTP.
	plain := full
	plain.Plugin = core.PluginInfo{Key: "plain"}
	want = "+openai.chat native native; +openai.embeddings native native; +openai.responses native native; openai.responses_ws converted fair; " +
		"anthropic.messages converted fair; anthropic.count_tokens converted local"
	require.Equal(t, want, protocolList(typeProtocols(g, plain, bindingConverters{})))
	// Without converters only the endpoints of the subset; no generation, none.
	require.Equal(t, "+openai.responses native native", protocolList(typeProtocols(g, chatgpt, nil)))
	require.Empty(t, typeProtocols(nil, chatgpt, bindingConverters{}))
}

// imageConverters are bindingConverters and the image protocol converted to
// responses by a converter that requires the model option, as the core's.
type imageConverters struct{ bindingConverters }

func (c imageConverters) Conversion(client, upstream string) (core.Conversion, bool) {
	if client != "openai.images" {
		return c.bindingConverters.Conversion(client, upstream)
	}
	conv, ok := fairConversion(client, upstream, upstream == "openai.responses")
	conv.Requires = []string{manifest.ConversionOptionModel}
	return conv, ok
}

// imageGen is protocolGen whose openai platform also has the images
// endpoint, and chatgpt in two flavours: as it is (no conversion options,
// as azure's types) and naming the model of the image conversion (as
// codex's).
func imageGen() (g *fakeGen, plain, withModel core.AccountTypeBinding) {
	g, plain, _ = protocolGen()
	for i := range g.plats {
		if g.plats[i].Platform.ID == "openai" {
			images := ep("POST", "/v1/images/generations", "openai.images", "usage")
			images.ID = "images"
			g.plats[i].Platform.Endpoints = append(g.plats[i].Platform.Endpoints, images)
		}
	}
	withModel = plain
	withModel.Type.ID = "chatgpt_images"
	withModel.Type.ConversionOptions = map[string]map[string]string{"openai.images": {manifest.ConversionOptionModel: "gpt-6-luna"}}
	return g, plain, withModel
}

// A protocol is selectable only when requests of it get through (design
// §E.1): a type declaring responses without the model the image converter
// requires neither lists the image protocol nor accepts it as a new extra
// protocol; the type naming the model does both.
func TestProtocolNeedingAnOption(t *testing.T) {
	g, plain, withModel := imageGen()
	ctx := context.Background()
	selectable := func(b core.AccountTypeBinding) []string {
		out := []string{}
		for _, sp := range selectableProtocols(ctx, g, b.Type, typeProtocols(g, b, imageConverters{})) {
			out = append(out, sp.Protocol)
		}
		return out
	}
	require.Equal(t, []string{"openai.chat", "openai.responses_ws", "anthropic.messages"}, selectable(plain))
	require.Equal(t, []string{"openai.chat", "openai.images", "openai.responses_ws", "anthropic.messages"}, selectable(withModel))
	require.False(t, core.ServesProtocol(g, plain, imageConverters{}, "openai.images"))
	require.True(t, core.ServesProtocol(g, withModel, imageConverters{}, "openai.images"))

	serving := func(b core.AccountTypeBinding) typeServing {
		return typeServing{protocols: typeProtocols(g, b, imageConverters{}), nativeOnly: nativeOnlyProtocols(g)}
	}
	_, fe := normalizeExtraProtocols(ctx, []string{"openai.chat", "openai.images"}, serving(plain), nil)
	require.Equal(t, []string{"extra_protocols[1]:unsupported"}, fieldErrors(fe))
	_, fe = normalizeExtraProtocols(ctx, []string{"openai.chat", "openai.images"}, serving(withModel), nil)
	require.Empty(t, fe)

	// An account that opened it before stays as it is: not served, stale.
	b := protocolBinding{extra: []string{"openai.images"}}
	require.NotContains(t, servedList(b.servedProtocols(serving(plain).protocols)), "openai.images")
	require.Equal(t, "openai.images converted[] extra stale", servedList(b.staleProtocols(serving(plain).protocols)))
	require.Contains(t, servedList(b.servedProtocols(serving(withModel).protocols)), "openai.images")
}

// fieldErrors renders field errors as "field:code".
func fieldErrors(fe []core.FieldError) []string {
	out := []string{}
	for _, e := range fe {
		out = append(out, e.Field+":"+e.Code)
	}
	return out
}

func TestNormalizeProtocols(t *testing.T) {
	g, chatgpt, _ := protocolGen()
	served := typeProtocols(g, chatgpt, bindingConverters{})
	ctx := context.Background()

	got, fe := normalizeProtocols(ctx, []string{" openai.responses ", "openai.responses", ""}, served)
	require.Empty(t, fe)
	require.Equal(t, []string{"openai.responses"}, got, "trimmed, repeated and blank dropped")

	got, fe = normalizeProtocols(ctx, []string{}, served)
	require.Empty(t, fe)
	require.NotNil(t, got, "[] stays a list: every declared protocol closed")

	_, fe = normalizeProtocols(ctx, []string{
		"openai.chat",            // not declared: an extra protocol, or per model
		"anthropic.messages",     // the same on another platform
		"anthropic.count_tokens", // follows its generation protocol
		"openai.embeddings",      // the type does not serve it
		"openai.responses_ws",    // a WebSocket it converts: an extra protocol too
		"nope.protocol",
	}, served)
	require.Equal(t, []string{"protocols[0]:cross_platform", "protocols[1]:cross_platform", "protocols[2]:invalid", "protocols[3]:unsupported",
		"protocols[4]:cross_platform", "protocols[5]:unsupported"}, fieldErrors(fe))
}

// An extra protocol is one the type serves through a conversion; one the
// account already has is kept though nothing serves it now.
func TestNormalizeExtraProtocols(t *testing.T) {
	g, chatgpt, _ := protocolGen()
	ts := typeServing{protocols: typeProtocols(g, chatgpt, bindingConverters{}), nativeOnly: nativeOnlyProtocols(g)}
	ctx := context.Background()

	got, fe := normalizeExtraProtocols(ctx, []string{" openai.chat ", "anthropic.messages", "openai.chat", ""}, ts, nil)
	require.Empty(t, fe)
	require.Equal(t, []string{"openai.chat", "anthropic.messages"}, got)
	got, fe = normalizeExtraProtocols(ctx, nil, ts, nil)
	require.Empty(t, fe)
	require.NotNil(t, got)

	in := []string{
		"openai.responses",       // declared
		"anthropic.count_tokens", // follows its generation protocol
		"gemini.count_tokens",    // follows its generation protocol too
		"openai.embeddings",      // nothing converts it
		"gemini.generate",        // nor this one
		"nope.protocol",
	}
	_, fe = normalizeExtraProtocols(ctx, in, ts, nil)
	require.Equal(t, []string{"extra_protocols[0]:native", "extra_protocols[1]:invalid", "extra_protocols[2]:invalid",
		"extra_protocols[3]:unsupported", "extra_protocols[4]:unsupported", "extra_protocols[5]:unsupported"}, fieldErrors(fe))
	// Only what the request adds must be served now; a saved protocol the
	// type has come to declare is not refused (rule one, CONTRACTS §157.8;
	// settleDeclaredExtras decides where it goes).
	got, fe = normalizeExtraProtocols(ctx, append([]string{"openai.responses"}, in[3:]...), ts, []string{"gemini.generate", "openai.embeddings", "openai.responses"})
	require.Equal(t, []string{"extra_protocols[3]:unsupported"}, fieldErrors(fe))
	require.Equal(t, []string{"openai.responses", "openai.embeddings", "gemini.generate"}, got)
	_, fe = normalizeExtraProtocols(ctx, in[:3], ts, in[:3])
	require.Equal(t, []string{"extra_protocols[1]:invalid", "extra_protocols[2]:invalid"}, fieldErrors(fe),
		"a saved value does not excuse a protocol that can never be an extra one")
}

func TestNormalizeModelProtocols(t *testing.T) {
	g, chatgpt, _ := protocolGen()
	served := typeProtocols(g, chatgpt, bindingConverters{})
	ctx := context.Background()
	rule := func(protocols []string, models ...string) core.ModelProtocolRule {
		return core.ModelProtocolRule{Models: models, Protocols: protocols}
	}
	own, converted := []string{"openai.responses", "openai.chat"}, []string{"anthropic.messages"} // chat is converted too

	got, fe := normalizeModelProtocols(ctx, []core.ModelProtocolRule{
		rule([]string{" anthropic.messages ", "anthropic.messages"}, " claude-sonnet-4-5 ", "claude-sonnet-4-5", ""),
		rule(append(own, converted...), "gpt-5.6"),
		rule(own, core.OtherModels),
	}, served)
	require.Empty(t, fe)
	require.Equal(t, []core.ModelProtocolRule{rule(converted, "claude-sonnet-4-5"), rule(append(own, converted...), "gpt-5.6"),
		rule(own, core.OtherModels)}, got)

	got, fe = normalizeModelProtocols(ctx, []core.ModelProtocolRule{}, served)
	require.Empty(t, fe)
	require.NotNil(t, got)

	_, fe = normalizeModelProtocols(ctx, []core.ModelProtocolRule{
		rule(own, "gpt-5.6", "bad model", "gpt-*"),
		rule(own, "gpt-5.6", "gpt-4o"),                // gpt-5.6 is in the first entry
		rule(own, core.OtherModels, "gpt-4.1"),        // * with company
		rule(own, core.OtherModels),                   // a second *
		rule(own),                                     // no model
		rule(nil, "o3"),                               // no protocol
		rule([]string{"anthropic.count_tokens"}, "a"), // follows messages
		rule([]string{"openai.embeddings", "openai.responses_ws", "gemini.generate"}, "b"), // the WebSocket converts
	}, served)
	require.Equal(t, []string{
		"model_protocols[0].models[1]:invalid", "model_protocols[0].models[2]:invalid",
		"model_protocols[1].models[0]:duplicate",
		"model_protocols[2].models:invalid",
		"model_protocols[3].models[0]:duplicate",
		"model_protocols[4].models:required",
		"model_protocols[5].protocols:required",
		"model_protocols[6].protocols[0]:invalid",
		"model_protocols[7].protocols[0]:unsupported", "model_protocols[7].protocols[2]:unsupported",
	}, fieldErrors(fe))

	many := make([]core.ModelProtocolRule, maxModelProtocols+1)
	for i := range many {
		many[i] = rule(own, fmt.Sprintf("m-%d", i))
	}
	models := make([]string, maxModels+1)
	for i := range models {
		models[i] = fmt.Sprintf("n-%d", i)
	}
	many[0].Models = models
	_, fe = normalizeModelProtocols(ctx, many, served)
	require.Equal(t, []string{"model_protocols[0].models:too_many", "model_protocols:too_many"}, fieldErrors(fe))
	_, fe = normalizeModelProtocols(ctx, many[1:], served)
	require.Empty(t, fe, "50 entries are accepted")
}

// A request is judged with the saved value of the field it leaves out; an
// account that would serve nothing is refused.
func TestCheckProtocols(t *testing.T) {
	g, chatgpt, _ := protocolGen()
	served := typeServing{protocols: typeProtocols(g, chatgpt, bindingConverters{}), nativeOnly: nativeOnlyProtocols(g)}
	ctx := context.Background()
	conversion := []core.ModelProtocolRule{{Models: []string{"claude-sonnet-4-5"}, Protocols: []string{"anthropic.messages"}}}
	ownOnly := []core.ModelProtocolRule{{Models: []string{"gpt-5.6"}, Protocols: []string{"openai.responses"}}}
	saved := func(protocols []string, rules []core.ModelProtocolRule, extra ...string) *row {
		return &row{Protocols: protocols, ExtraProtocols: extra, ModelProtocols: []byte(modelProtocolsJSON(rules))}
	}
	closed := httpapi.Nullable[[]string]{Set: true, Valid: true, V: []string{}}
	chat, none, stale := &[]string{"openai.chat"}, &[]string{}, &[]string{"gemini.generate", "openai.chat"}
	for _, tc := range []struct {
		name string
		in   input
		cur  *row
		want []string
	}{
		{name: "nothing sent", in: input{}, cur: saved([]string{}, nil)},
		{name: "create, every own protocol closed", in: input{Protocols: closed}, want: []string{"protocols:no_protocol"}},
		{name: "create, closed with a conversion", in: input{Protocols: closed, ModelProtocols: &conversion}},
		{name: "create, closed with own rules only", in: input{Protocols: closed, ModelProtocols: &ownOnly}, want: []string{"protocols:no_protocol"}},
		{name: "create, all protocols", in: input{Protocols: httpapi.Nullable[[]string]{Set: true}}},
		{name: "update closes, the saved rules convert", in: input{Protocols: closed}, cur: saved(nil, conversion)},
		{name: "update closes, the saved rules do not", in: input{Protocols: closed}, cur: saved(nil, ownOnly), want: []string{"protocols:no_protocol"}},
		{name: "update drops the conversion of a closed account", in: input{ModelProtocols: &ownOnly}, cur: saved([]string{}, conversion),
			want: []string{"protocols:no_protocol"}},
		{name: "update drops the rules of an open account", in: input{ModelProtocols: &[]core.ModelProtocolRule{}}, cur: saved([]string{"openai.responses"}, conversion)},
		{name: "update reopens", in: input{Protocols: httpapi.Nullable[[]string]{Set: true}}, cur: saved([]string{}, conversion)},
		{name: "an item error hides no_protocol", in: input{Protocols: httpapi.Nullable[[]string]{Set: true, Valid: true, V: []string{"anthropic.messages"}}},
			want: []string{"protocols[0]:cross_platform"}},

		{name: "create, closed with an extra protocol", in: input{Protocols: closed, ExtraProtocols: chat}},
		{name: "create, closed with no extra protocol", in: input{Protocols: closed, ExtraProtocols: none}, want: []string{"protocols:no_protocol"}},
		{name: "update closes, the saved extra protocols convert", in: input{Protocols: closed}, cur: saved(nil, nil, "openai.chat")},
		{name: "update drops the extra protocols of a closed account", in: input{ExtraProtocols: none}, cur: saved([]string{}, nil, "openai.chat"),
			want: []string{"protocols:no_protocol"}},
		{name: "create, an extra protocol nothing serves", in: input{ExtraProtocols: stale}, want: []string{"extra_protocols[0]:unsupported"}},
		{name: "update keeps an extra protocol nothing serves now", in: input{ExtraProtocols: stale}, cur: saved(nil, nil, "gemini.generate")},
		{name: "a declared protocol is no extra one", in: input{ExtraProtocols: &[]string{"openai.responses"}}, want: []string{"extra_protocols[0]:native"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ElementsMatch(t, tc.want, fieldErrors(tc.in.checkProtocols(ctx, served, tc.cur)))
		})
	}
	// The request is normalized in place.
	in := input{Protocols: httpapi.Nullable[[]string]{Set: true, Valid: true, V: []string{" openai.responses ", "openai.responses"}},
		ExtraProtocols: &[]string{" openai.chat ", "openai.chat"},
		ModelProtocols: &[]core.ModelProtocolRule{{Models: []string{" gpt-5.6 "}, Protocols: []string{"openai.chat", "openai.chat"}}}}
	require.Empty(t, in.checkProtocols(ctx, served, nil))
	require.Equal(t, []string{"openai.responses"}, in.Protocols.V)
	require.Equal(t, []string{"openai.chat"}, *in.ExtraProtocols)
	require.Equal(t, []core.ModelProtocolRule{{Models: []string{"gpt-5.6"}, Protocols: []string{"openai.chat"}}}, *in.ModelProtocols)
}

// servedList renders served protocols as "protocol via[models]", then the
// source of a converted one and "-n" for n overridden models; "*" marks a
// protocol open to every model no rule lists.
func servedList(served []ServedProtocol) string {
	var s []string
	for _, p := range served {
		models := "*"
		if p.Models != nil {
			models = strings.Join(p.Models, ",")
		}
		item := p.Protocol + " " + p.Via + "[" + models + "]"
		if p.Source != "" {
			item += " " + p.Source
		}
		if p.OverriddenModels > 0 {
			item += fmt.Sprintf(" -%d", p.OverriddenModels)
		}
		if p.Stale {
			item += " stale"
		}
		s = append(s, item)
	}
	return strings.Join(s, "; ")
}

func TestServedProtocols(t *testing.T) {
	g, chatgpt, _ := protocolGen()
	served := typeProtocols(g, chatgpt, bindingConverters{})
	const (
		declared = "openai.responses native[*]"
		messages = "anthropic.messages"
		chat     = "openai.chat"
	)
	// on is a converted protocol with its count_tokens, which follows it.
	on := func(protocol, rest string) string {
		out := protocol + " converted" + rest
		if protocol == messages {
			out += "; anthropic.count_tokens converted" + strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(rest, " -1"), " -2"), " -3")
		}
		return out
	}
	rules := []core.ModelProtocolRule{
		{Models: []string{"claude-sonnet-4-5", "claude-opus-4-1"}, Protocols: []string{messages}},
		{Models: []string{"gpt-5.6"}, Protocols: []string{chat, "openai.responses", messages}},
	}
	other := core.ModelProtocolRule{Models: []string{core.OtherModels}, Protocols: []string{"openai.responses", messages}}
	for _, tc := range []struct {
		name string
		b    protocolBinding
		want string
	}{
		{name: "no binding: the declared protocols, no conversion", want: declared},
		{name: "bound to one protocol", b: protocolBinding{protocols: []string{"openai.responses"}}, want: declared},
		{name: "every declared protocol closed", b: protocolBinding{protocols: []string{}}, want: ""},
		{name: "an extra protocol, for every model", b: protocolBinding{extra: []string{chat}}, want: declared + "; " + on(chat, "[*] extra")},
		{name: "an extra protocol, count_tokens following", b: protocolBinding{extra: []string{messages}}, want: declared + "; " + on(messages, "[*] extra")},
		{name: "an extra protocol survives closed declared ones", b: protocolBinding{protocols: []string{}, extra: []string{chat}}, want: on(chat, "[*] extra")},
		{name: "conversions enabled for listed models", b: protocolBinding{rules: rules},
			want: declared + "; " + on(chat, "[gpt-5.6] model_rule") + "; " + on(messages, "[claude-opus-4-1,claude-sonnet-4-5,gpt-5.6] model_rule")},
		{name: "a conversion survives closed declared protocols", b: protocolBinding{protocols: []string{}, rules: rules[:1]},
			want: on(messages, "[claude-opus-4-1,claude-sonnet-4-5] model_rule")},
		{name: "a listed declared protocol the account closed is not served", b: protocolBinding{protocols: []string{}, rules: rules[1:]},
			want: on(chat, "[gpt-5.6] model_rule") + "; " + on(messages, "[gpt-5.6] model_rule")},
		{name: "the other models rule decides the unlisted models", b: protocolBinding{rules: append(rules[1:2:2], other)},
			want: declared + "; " + on(chat, "[gpt-5.6] model_rule") + "; " + on(messages, "[*] model_rule")},
		{name: "a rule keeps its models off an extra protocol", b: protocolBinding{extra: []string{chat, messages}, rules: rules[:1]},
			want: declared + "; " + on(chat, "[*] extra -2") + "; " + on(messages, "[*] extra")},
		{name: "the other models rule covers an extra protocol", b: protocolBinding{extra: []string{chat}, rules: []core.ModelProtocolRule{other}},
			want: declared + "; " + on(messages, "[*] model_rule")},
		{name: "an extra protocol only a rule still opens", b: protocolBinding{models: []string{"gpt-5.6", "gpt-4o", "o3"}, extra: []string{chat}, rules: append(rules[1:2:2], other)},
			want: declared + "; " + on(chat, "[gpt-5.6] model_rule -2") + "; " + on(messages, "[*] model_rule")},
		{name: "models outside the account's model list are left out", b: protocolBinding{models: []string{"gpt-5.6", "claude-opus-4-1", "gpt-4o"}, extra: []string{chat}, rules: rules},
			want: declared + "; " + on(chat, "[*] extra -1") + "; " + on(messages, "[claude-opus-4-1,gpt-5.6] model_rule")},
		{name: "a model list whose every model has a rule leaves no other model", b: protocolBinding{models: []string{"gpt-5.6", "claude-opus-4-1"}, rules: rules},
			want: "openai.responses native[gpt-5.6]; " + on(chat, "[gpt-5.6] model_rule") + "; " + on(messages, "[claude-opus-4-1,gpt-5.6] model_rule")},
		{name: "a protocol none of the listed models is served on is not listed", b: protocolBinding{models: []string{"claude-opus-4-1"}, rules: rules[:1]},
			want: on(messages, "[claude-opus-4-1] model_rule")},
		{name: "the other models rule converts no model when the model list has none left", b: protocolBinding{models: []string{"gpt-5.6"}, rules: append(rules[1:2:2], other)},
			want: "openai.responses native[gpt-5.6]; " + on(chat, "[gpt-5.6] model_rule") + "; " + on(messages, "[gpt-5.6] model_rule")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := tc.b.servedProtocols(served)
			require.NotNil(t, got)
			require.Equal(t, tc.want, servedList(got))
			requireServedAsScheduled(t, tc.b, served, []string{"gpt-5.6", "claude-opus-4-1", "gpt-4o", "unlisted"})
		})
	}
	hops := (protocolBinding{extra: []string{chat}}).servedProtocols(served)[1]
	require.Equal(t, ServedProtocol{Protocol: chat, Via: viaConverted, Source: sourceExtra, Grade: "fair", Hops: []string{chat, "openai.responses"},
		InboundProvider: "core", OutboundProvider: "acme"}, hops)

	// An extra protocol nothing serves now is no served protocol; the
	// account's page lists it as stale.
	b := protocolBinding{extra: []string{"gemini.generate", chat}}
	require.Equal(t, declared+"; "+on(chat, "[*] extra"), servedList(b.servedProtocols(served)))
	require.Equal(t, "gemini.generate converted[] extra stale", servedList(b.staleProtocols(served)))
	require.Empty(t, (protocolBinding{extra: []string{chat}}).staleProtocols(served))
}

// requireServedAsScheduled checks the view against the scheduler, model by
// model: a protocol lists a model exactly when the account's model list
// holds it and the compiled rules serve it there. null stands for the models
// no rule names, of which the account then has at least one; the models a
// rule names are not told apart under it.
func requireServedAsScheduled(t *testing.T, b protocolBinding, served []typeProtocol, models []string) {
	t.Helper()
	compiled := b.compile()
	view := map[string]ServedProtocol{}
	for _, sp := range b.servedProtocols(served) {
		view[sp.Protocol] = sp
	}
	named, others := b.boundModels()
	for _, tp := range served {
		sp, open := view[tp.protocol]
		require.False(t, open && sp.Models == nil && !others, "%s: open to other models the account does not have", tp.protocol)
		for _, model := range models {
			_, schedules := compiled.Serves(model, tp.protocol, tp.cross)
			schedules = schedules && (len(b.models) == 0 || slices.Contains(b.models, model))
			isNamed := slices.Contains(named, model)
			switch {
			case !open:
				require.False(t, schedules, "%s on %s, not shown", model, tp.protocol)
			case sp.Models != nil:
				require.Equal(t, slices.Contains(sp.Models, model), schedules, "%s on %s", model, tp.protocol)
			case !isNamed:
				require.Equal(t, len(b.models) == 0 || slices.Contains(b.models, model), schedules, "%s on %s, shown for every other model", model, tp.protocol)
			}
		}
	}
}

// Random bindings: whatever the model list, protocols, extra protocols and rules, the view of
// what the account serves is what the scheduler decides.
func TestServedProtocolsMatchScheduling(t *testing.T) {
	g, plain, withModel := imageGen()
	models := []string{"a", "b", "c", "d"}
	// The last protocol needs a conversion option: only withModel sets it,
	// so plain neither shows nor schedules it whatever the account opens.
	protocols := []string{"openai.responses", "openai.chat", "anthropic.messages", "openai.images"}
	rnd := rand.New(rand.NewPCG(1, 2))
	some := func(of []string) []string {
		out := []string{}
		for _, v := range of {
			if rnd.IntN(2) == 0 {
				out = append(out, v)
			}
		}
		return out
	}
	for _, tc := range []struct {
		b      core.AccountTypeBinding
		images bool
	}{{plain, false}, {withModel, true}} {
		served := typeProtocols(g, tc.b, imageConverters{})
		require.Equal(t, tc.images, findProtocol(served, "openai.images") != nil, tc.b.Type.ID)
		for range 5000 {
			b := protocolBinding{models: some(models)}
			if rnd.IntN(2) == 0 {
				b.protocols = some(protocols[:2])
			}
			if rnd.IntN(2) == 0 {
				b.extra = some(protocols[1:])
			}
			for _, m := range some(append([]string{core.OtherModels}, models...)) {
				b.rules = append(b.rules, core.ModelProtocolRule{Models: []string{m}, Protocols: some(protocols)})
			}
			requireServedAsScheduled(t, b, served, append([]string{"unlisted"}, models...))
			for _, sp := range b.servedProtocols(served) {
				require.NotNil(t, findProtocol(served, sp.Protocol), "%s shown though the type does not route it", sp.Protocol)
			}
		}
	}
}

// The binding is saved by create and PATCH, each field replaced as a whole,
// read back in the list and the detail, and reaches the gateway through
// Load. GET /accounts/:id adds what the account serves.
func TestAccountProtocolBinding(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	path := func(id int64) string { return fmt.Sprintf("/accounts/%d", id) }
	served := func(out map[string]any) string {
		var s []string
		for _, v := range data(out)["served_protocols"].([]any) {
			p := v.(map[string]any)
			models := "*"
			if list, ok := p["models"].([]any); ok {
				models = strings.Trim(fmt.Sprint(list), "[]")
			}
			item := fmt.Sprintf("%v %v %v[%s]", p["protocol"], p["via"], p["grade"], models)
			if p["source"] != nil {
				item += fmt.Sprintf(" %v", p["source"])
			}
			if p["stale"] == true {
				item += " stale"
			}
			require.Contains(t, p, "overridden_models")
			s = append(s, item)
		}
		return strings.Join(s, "; ")
	}
	const own = "anthropic.messages native native[*]; anthropic.count_tokens native native[*]"

	// Without a binding: null, [], and the protocols of the type's platform.
	plain := e.mkAccount("sk-good-key-123")
	code, out := e.do("GET", path(plain), nil)
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Nil(t, data(out)["protocols"])
	require.Contains(t, data(out), "protocols")
	require.Equal(t, []any{}, data(out)["model_protocols"])
	require.Equal(t, []any{}, data(out)["extra_protocols"], "never null")
	require.Equal(t, own, served(out))
	acc, err := e.svc.Load(ctx, plain)
	require.NoError(t, err)
	require.Nil(t, acc.ProtocolRules)

	rules := []any{map[string]any{"models": []any{"gpt-5.6", "gpt-5.6-mini"}, "protocols": []any{"openai.chat", "anthropic.messages"}}}
	code, out = e.do("POST", "/accounts", map[string]any{"name": "bound", "plugin_key": "anthropic", "type": "apikey",
		"credentials": map[string]any{"api_key": "sk-good-key-123"},
		"protocols":   []string{"anthropic.messages"}, "model_protocols": rules})
	require.Equal(t, 201, code, fmt.Sprint(out))
	id := int64(data(out)["id"].(float64))
	require.Equal(t, []any{"anthropic.messages"}, data(out)["protocols"])
	require.Equal(t, rules, data(out)["model_protocols"])
	require.Equal(t, []any{}, data(out)["extra_protocols"], "a create without extra_protocols opens none")
	require.Equal(t, own+"; openai.chat converted fair[gpt-5.6 gpt-5.6-mini] model_rule", served(out))

	// The list carries the fields, not what they amount to.
	_, out = e.do("GET", "/accounts?q=bound", nil)
	item := out["data"].([]any)[0].(map[string]any)
	require.Equal(t, []any{"anthropic.messages"}, item["protocols"])
	require.Equal(t, rules, item["model_protocols"])
	require.NotContains(t, item, "served_protocols")

	acc, err = e.svc.Load(ctx, id)
	require.NoError(t, err)
	for _, q := range []struct {
		model, protocol string
		cross           bool
		want            string
	}{
		{"gpt-5.6", "openai.chat", true, ""},
		{"gpt-5.6", "anthropic.messages", false, ""},
		{"gpt-5.6", "anthropic.count_tokens", false, ""},
		{"claude-sonnet-4-5", "openai.chat", true, core.SchedConversionNotEnabled},
		{"claude-sonnet-4-5", "anthropic.messages", false, ""},
	} {
		reason, _ := acc.ProtocolRules.Serves(q.model, q.protocol, q.cross)
		require.Equal(t, q.want, reason, "%s on %s", q.model, q.protocol)
	}

	// A PATCH without the fields keeps both.
	code, out = e.do("PATCH", path(id), map[string]any{"name": "renamed"})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{"anthropic.messages"}, data(out)["protocols"])
	require.Equal(t, rules, data(out)["model_protocols"])

	// Each field is replaced as a whole, audited by name, and the change is
	// broadcast (account:changed) so every node drops its snapshots.
	changes := e.recordAccountChanges()
	code, out = e.do("PATCH", path(id), map[string]any{"protocols": []string{}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{}, data(out)["protocols"])
	require.Equal(t, "openai.chat converted fair[gpt-5.6 gpt-5.6-mini] model_rule", served(out))
	require.NotEmpty(t, changes())
	audits := e.audits("account", id)
	require.Equal(t, map[string]any{"fields": []any{"protocols"}}, audits[len(audits)-1].Detail)
	acc, err = e.svc.Load(ctx, id)
	require.NoError(t, err, "account:changed dropped the cached account")
	reason, _ := acc.ProtocolRules.Serves("claude-sonnet-4-5", "anthropic.messages", false)
	require.Equal(t, core.SchedProtocolClosed, reason)

	// Dropping the conversion would leave the account serving nothing.
	code, out = e.do("PATCH", path(id), map[string]any{"model_protocols": []any{}})
	require.Equal(t, 400, code, fmt.Sprint(out))
	require.Equal(t, []string{"protocols:no_protocol"}, fieldsOf(out))

	code, out = e.do("PATCH", path(id), map[string]any{"protocols": nil, "model_protocols": []any{}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Nil(t, data(out)["protocols"])
	require.Equal(t, []any{}, data(out)["model_protocols"])
	require.Equal(t, own, served(out))
	audits = e.audits("account", id)
	require.Equal(t, map[string]any{"fields": []any{"protocols", "model_protocols"}}, audits[len(audits)-1].Detail)
	acc, err = e.svc.Load(ctx, id)
	require.NoError(t, err)
	require.Nil(t, acc.ProtocolRules)
	var protocols *string
	var modelProtocols string
	require.NoError(t, e.db.SQL.QueryRowContext(ctx, `SELECT protocols::text, model_protocols::text FROM accounts WHERE id = $1`, id).
		Scan(&protocols, &modelProtocols))
	require.Nil(t, protocols, "null is stored as NULL")
	require.Equal(t, "[]", modelProtocols)

	// The extra protocols open a conversion for the models no entry covers:
	// replaced as a whole, kept by a PATCH without them, audited by name.
	code, out = e.do("PATCH", path(id), map[string]any{"extra_protocols": []string{" openai.chat ", "openai.chat"},
		"model_protocols": []any{map[string]any{"models": []any{"claude-opus-4-1"}, "protocols": []any{"anthropic.messages"}}}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{"openai.chat"}, data(out)["extra_protocols"])
	require.Equal(t, own+"; openai.chat converted fair[*] extra", served(out))
	require.EqualValues(t, 1, data(out)["served_protocols"].([]any)[2].(map[string]any)["overridden_models"])
	audits = e.audits("account", id)
	require.Equal(t, map[string]any{"fields": []any{"extra_protocols", "model_protocols"}}, audits[len(audits)-1].Detail)
	_, out = e.do("GET", "/accounts?q=renamed", nil)
	require.Equal(t, []any{"openai.chat"}, out["data"].([]any)[0].(map[string]any)["extra_protocols"])
	code, out = e.do("PATCH", path(id), map[string]any{"name": "renamed again"})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{"openai.chat"}, data(out)["extra_protocols"])
	acc, err = e.svc.Load(ctx, id)
	require.NoError(t, err)
	reason, _ = acc.ProtocolRules.Serves("gpt-5.6", "openai.chat", true)
	require.Equal(t, "", reason)
	reason, _ = acc.ProtocolRules.Serves("claude-opus-4-1", "openai.chat", true)
	require.Equal(t, core.SchedModelProtocolClosed, reason)
	// With the declared protocols closed the extra one keeps the account
	// serving; without either it would serve nothing.
	code, out = e.do("PATCH", path(id), map[string]any{"protocols": []string{}, "model_protocols": []any{}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, "openai.chat converted fair[*] extra", served(out))
	code, out = e.do("PATCH", path(id), map[string]any{"extra_protocols": []string{}})
	require.Equal(t, 400, code, fmt.Sprint(out))
	require.Equal(t, []string{"protocols:no_protocol"}, fieldsOf(out))
	code, out = e.do("PATCH", path(id), map[string]any{"protocols": nil, "extra_protocols": []string{}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{}, data(out)["extra_protocols"])
	acc, err = e.svc.Load(ctx, id)
	require.NoError(t, err)
	require.Nil(t, acc.ProtocolRules)
	var stored string
	require.NoError(t, e.db.SQL.QueryRowContext(ctx, `SELECT extra_protocols::text FROM accounts WHERE id = $1`, id).Scan(&stored))
	require.Equal(t, "{}", stored)

	// Refused protocols are reported at their place, on create and update.
	bad := map[string]any{"protocols": []string{"anthropic.messages", "openai.chat", "anthropic.count_tokens"},
		"extra_protocols": []string{"anthropic.messages", "anthropic.count_tokens", "openai.embeddings", "openai.chat"},
		"model_protocols": []any{
			map[string]any{"models": []any{"a", "*"}, "protocols": []any{"openai.embeddings"}},
			map[string]any{"models": []any{"a"}, "protocols": []any{}},
		}}
	want := []string{"protocols[1]:cross_platform", "protocols[2]:invalid",
		"extra_protocols[0]:native", "extra_protocols[1]:invalid", "extra_protocols[2]:unsupported", "model_protocols[0].models:invalid",
		"model_protocols[0].protocols[0]:unsupported", "model_protocols[1].models[0]:duplicate", "model_protocols[1].protocols:required"}
	code, out = e.do("PATCH", path(id), bad)
	require.Equal(t, 400, code, fmt.Sprint(out))
	require.ElementsMatch(t, want, fieldsOf(out))
	bad["name"], bad["plugin_key"], bad["type"], bad["credentials"] = "refused", "anthropic", "apikey", map[string]any{"api_key": "sk-good-key-123"}
	code, out = e.do("POST", "/accounts", bad)
	require.Equal(t, 400, code, fmt.Sprint(out))
	require.ElementsMatch(t, want, fieldsOf(out))
	code, out = e.do("POST", "/accounts", map[string]any{"name": "closed", "plugin_key": "anthropic", "type": "apikey",
		"credentials": map[string]any{"api_key": "sk-good-key-123"}, "protocols": []string{}})
	require.Equal(t, 400, code, fmt.Sprint(out))
	require.Equal(t, []string{"protocols:no_protocol"}, fieldsOf(out))

	// The protocols of a type are only known while its plugin is enabled.
	e.reg.set(&fakeGen{})
	code, out = e.do("PATCH", path(id), map[string]any{"protocols": []string{"anthropic.messages"}})
	require.Equal(t, 503, code, fmt.Sprint(out))
	code, out = e.do("GET", path(id), nil)
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{}, data(out)["served_protocols"])
}

// The group snapshot compiles the binding of the accounts that have one and
// leaves the others without (the NULL, NULL most accounts read as).
func TestGroupSnapshotProtocolRules(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	group := testutil.InsertGroup(t, e.db, "bound")
	create := func(name string, extra map[string]any) int64 {
		body := map[string]any{"name": name, "plugin_key": "anthropic", "type": "apikey", "group_ids": []int64{group},
			"credentials": map[string]any{"api_key": "sk-good-key-123"}}
		for k, v := range extra {
			body[k] = v
		}
		code, out := e.do("POST", "/accounts", body)
		require.Equal(t, 201, code, fmt.Sprint(out))
		return int64(data(out)["id"].(float64))
	}
	plain := create("plain", nil)
	bound := create("bound", map[string]any{"protocols": []string{"anthropic.messages"}})
	converting := create("converting", map[string]any{"model_protocols": []any{
		map[string]any{"models": []any{"gpt-5.6"}, "protocols": []any{"openai.chat"}},
		map[string]any{"models": []any{"*"}, "protocols": []any{"anthropic.messages"}}}})

	snap, err := readGroupSnap(store.G(ctx, e.db.Gorm), e.gen, group)
	require.NoError(t, err)
	rules := map[int64]*core.ProtocolRules{}
	for _, r := range snap.refs {
		rules[r.ID] = r.ProtocolRules
	}
	require.Len(t, rules, 3)
	require.Nil(t, rules[plain])
	require.NotNil(t, rules[bound])
	require.NotNil(t, rules[converting])
	serves := func(id int64, model, protocol string, cross bool) string {
		reason, _ := rules[id].Serves(model, protocol, cross)
		return reason
	}
	require.Equal(t, "", serves(plain, "m", "anthropic.messages", false))
	require.Equal(t, core.SchedConversionNotEnabled, serves(plain, "m", "openai.chat", true))
	require.Equal(t, "", serves(bound, "m", "anthropic.messages", false))
	require.Equal(t, core.SchedConversionNotEnabled, serves(bound, "m", "openai.chat", true))
	require.Equal(t, "", serves(converting, "gpt-5.6", "openai.chat", true))
	require.Equal(t, core.SchedModelProtocolClosed, serves(converting, "gpt-5.6", "anthropic.messages", false))
	require.Equal(t, "", serves(converting, "claude-sonnet-4-5", "anthropic.messages", false))
	require.Equal(t, core.SchedModelProtocolClosed, serves(converting, "claude-sonnet-4-5", "openai.chat", true))

	// Candidates hands the cached snapshot to the gateway; a changed binding
	// replaces it at once on the node that saved it.
	bindingOf := func(id int64) *core.ProtocolRules {
		refs, err := e.svc.Candidates(ctx, group, nil)
		require.NoError(t, err)
		require.Len(t, refs, 3)
		for _, r := range refs {
			if r.ID == id {
				return r.ProtocolRules
			}
		}
		t.Fatalf("account %d is no candidate", id)
		return nil
	}
	require.Nil(t, bindingOf(plain))
	require.NotNil(t, bindingOf(bound))
	code, out := e.do("PATCH", fmt.Sprintf("/accounts/%d", plain), map[string]any{"protocols": []string{}, "model_protocols": []any{
		map[string]any{"models": []any{"gpt-5.6"}, "protocols": []any{"openai.chat"}}}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	reason, _ := bindingOf(plain).Serves("m", "anthropic.messages", false)
	require.Equal(t, core.SchedProtocolClosed, reason)
	code, out = e.do("PATCH", fmt.Sprintf("/accounts/%d", plain), map[string]any{"protocols": nil, "model_protocols": []any{}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Nil(t, bindingOf(plain))
}

// The protocols of a group are those its live accounts serve, counted per
// account, whatever their status.
func TestGroupServedProtocols(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	group, empty, other := testutil.InsertGroup(t, e.db, "served"), testutil.InsertGroup(t, e.db, "empty"), testutil.InsertGroup(t, e.db, "other")
	create := func(name, plugin, typ string, extra map[string]any) int64 {
		body := map[string]any{"name": name, "plugin_key": plugin, "type": typ, "group_ids": []int64{group},
			"credentials": map[string]any{"api_key": "sk-good-key-123"}}
		for k, v := range extra {
			body[k] = v
		}
		code, out := e.do("POST", "/accounts", body)
		require.Equal(t, 201, code, fmt.Sprint(out))
		return int64(data(out)["id"].(float64))
	}
	// list reads all the groups at once and renders those of groupID.
	list := func(groupID int64) string {
		all, err := e.svc.GroupServedProtocols(ctx, []int64{group, empty, other})
		require.NoError(t, err)
		require.Len(t, all, 3)
		got := all[groupID]
		require.NotNil(t, got)
		var s []string
		for _, p := range got {
			s = append(s, fmt.Sprintf("%s=%d", p.Protocol, p.Accounts))
		}
		return strings.Join(s, " ")
	}
	require.Equal(t, "", list(empty))

	create("elsewhere", "anthropic", "apikey", map[string]any{"group_ids": []int64{other}})
	require.Equal(t, "", list(group), "accounts of another group are not counted")
	require.Equal(t, "anthropic.messages=1 anthropic.count_tokens=1", list(other))
	create("plain", "anthropic", "apikey", nil)
	create("relay", "relay", "relay_key", nil)
	require.Equal(t, "anthropic.messages=2 anthropic.count_tokens=2", list(group), "no conversion without a rule")

	disabled := create("converting", "anthropic", "apikey", map[string]any{"status": "disabled", "protocols": []string{},
		"model_protocols": []any{map[string]any{"models": []any{"gpt-5.6"}, "protocols": []any{"openai.chat"}}}})
	create("video", "video", "vkey", nil)
	// In the generation's endpoint order: the plugin platform, openai, anthropic.
	require.Equal(t, "aivideo.gen=1 openai.chat=1 anthropic.messages=2 anthropic.count_tokens=2", list(group))

	code, _ := e.do("DELETE", fmt.Sprintf("/accounts/%d", disabled), nil)
	require.Equal(t, 204, code)
	require.Equal(t, "aivideo.gen=1 anthropic.messages=2 anthropic.count_tokens=2", list(group))

	// An account whose plugin is not enabled serves nothing.
	e.reg.set(&fakeGen{})
	require.Equal(t, "", list(group))
}

// The impact of a converter counts each account type once, whatever the
// order of the accounts' ids.
func TestConverterImpactTypes(t *testing.T) {
	e := setup(t)
	for i, a := range [][2]string{{"relay", "relay_key"}, {"anthropic", "apikey"}, {"relay", "relay_key"}, {"anthropic", "apikey"}} {
		code, out := e.do("POST", "/accounts", map[string]any{"name": fmt.Sprintf("%s-%d", a[0], i), "plugin_key": a[0], "type": a[1],
			"credentials": map[string]any{"api_key": "sk-good-key-123"}, "extra_protocols": []string{"openai.chat"}})
		require.Equal(t, 201, code, fmt.Sprint(out))
	}
	impact, err := e.svc.ConverterImpact(context.Background(), "openai.chat")
	require.NoError(t, err)
	require.Equal(t, 4, impact.Accounts)
	require.Equal(t, []core.ConverterImpactType{
		{PluginKey: "anthropic", Type: "apikey", Label: core.LocalizedText{"en": "API Key", "zh": "API Key"}, Accounts: 2},
		{PluginKey: "relay", Type: "relay_key", Label: core.LocalizedText{"en": "Relay key"}, Accounts: 2},
	}, impact.AccountTypes)
}

// Who uses the conversions of a protocol: counted for the protocols page
// (core.ProtocolUsage) and listed in the caller's scope.
func TestProtocolUsage(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	create := func(name string, extra map[string]any) int64 {
		body := map[string]any{"name": name, "plugin_key": "anthropic", "type": "apikey", "credentials": map[string]any{"api_key": "sk-good-key-123"}}
		for k, v := range extra {
			body[k] = v
		}
		code, out := e.do("POST", "/accounts", body)
		require.Equal(t, 201, code, fmt.Sprint(out))
		return int64(data(out)["id"].(float64))
	}
	plain := create("plain", nil)
	ticked := create("ticked", map[string]any{"extra_protocols": []string{"openai.chat"}})
	ruled := create("ruled", map[string]any{"model_protocols": []any{map[string]any{"models": []any{"gpt-5.6", "gpt-5.6-mini"}, "protocols": []any{"openai.chat"}}}})
	// An extra protocol no conversion serves any more is stale.
	_, err := e.db.SQL.ExecContext(ctx, `UPDATE accounts SET extra_protocols = '{gone.chat}' WHERE id = $1`, plain)
	require.NoError(t, err)

	counts, err := e.svc.ProtocolAccounts(ctx)
	require.NoError(t, err)
	require.Equal(t, map[string]core.ProtocolAccounts{"openai.chat": {Extra: 1, ModelRule: 1}, "gone.chat": {Stale: 1}}, counts)

	impact, err := e.svc.ConverterImpact(ctx, "openai.chat")
	require.NoError(t, err)
	require.Equal(t, 2, impact.Accounts)
	require.NotEmpty(t, impact.Endpoints)
	require.Equal(t, []core.ConverterImpactType{{PluginKey: "anthropic", Type: "apikey", Label: core.LocalizedText{"en": "API Key", "zh": "API Key"}, Accounts: 2}}, impact.AccountTypes)
	impact, err = e.svc.ConverterImpact(ctx, "gone.chat")
	require.NoError(t, err)
	require.Equal(t, core.ConverterImpact{Endpoints: []string{}, AccountTypes: []core.ConverterImpactType{}}, impact, "a stale protocol is served by nobody")

	list := func(query string) (items []any, total float64) {
		code, out := e.do("GET", "/protocols/"+query, nil)
		require.Equal(t, 200, code, fmt.Sprint(out))
		return data(out)["items"].([]any), data(out)["total"].(float64)
	}
	items, total := list("openai.chat/accounts")
	require.EqualValues(t, 2, total)
	require.Equal(t, map[string]any{"id": float64(ticked), "name": "ticked", "plugin_key": "anthropic", "type": "apikey",
		"type_label": map[string]any{"en": "API Key", "zh": "API Key"}, "source": "extra", "models": nil, "stale": false}, items[0])
	require.Equal(t, "model_rule", items[1].(map[string]any)["source"])
	require.EqualValues(t, 2, items[1].(map[string]any)["models"])
	require.EqualValues(t, ruled, items[1].(map[string]any)["id"])
	items, total = list("openai.chat/accounts?page=2&page_size=1")
	require.EqualValues(t, 2, total)
	require.Len(t, items, 1)
	items, _ = list("openai.chat/accounts?stale=true")
	require.Empty(t, items)
	items, total = list("gone.chat/accounts?stale=true")
	require.EqualValues(t, 1, total)
	require.Equal(t, true, items[0].(map[string]any)["stale"])
	// The accounts whose type declares the protocol.
	items, total = list("anthropic.messages/accounts?side=outbound")
	require.EqualValues(t, 3, total)
	require.Equal(t, "declared", items[0].(map[string]any)["source"])
	_, total = list("openai.chat/accounts?side=outbound")
	require.EqualValues(t, 0, total)
}

// Rule one through the API (CONTRACTS §157.8): an account whose explicit
// protocols leave out a protocol its type has come to declare, opened in
// extra_protocols before (M2), serves it (rule two); the first save of its
// binding moves it into protocols, shown ticked, and unticking it then
// closes it.
func TestAccountRuleOneMovesDeclaredExtras(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	id := e.mkAccount("sk-good-key-123")
	path := fmt.Sprintf("/accounts/%d", id)
	_, err := e.db.SQL.ExecContext(ctx, `UPDATE accounts SET protocols = '{}', extra_protocols = '{anthropic.messages,openai.chat}' WHERE id = $1`, id)
	require.NoError(t, err)
	opened := func() bool {
		t.Helper()
		acc, err := e.svc.Load(ctx, id)
		require.NoError(t, err)
		_, ok := acc.ProtocolRules.Serves("claude-sonnet-4-5", "anthropic.messages", false)
		return ok
	}
	e.svc.invalidateNode(core.AccountChange{AccountID: id})
	require.True(t, opened(), "rule two opens it before any save")

	// The console saves its binding as it shows it: protocols without it.
	code, out := e.do("PATCH", path, map[string]any{"protocols": []string{}, "extra_protocols": []string{"openai.chat"}, "model_protocols": []any{}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{"anthropic.messages"}, data(out)["protocols"], "moved into protocols: ticked")
	require.Equal(t, []any{"openai.chat"}, data(out)["extra_protocols"])
	require.True(t, opened())

	code, out = e.do("PATCH", path, map[string]any{"protocols": []string{}, "extra_protocols": []string{"openai.chat"}, "model_protocols": []any{}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Equal(t, []any{}, data(out)["protocols"])
	require.Equal(t, []any{"openai.chat"}, data(out)["extra_protocols"])
	require.False(t, opened(), "unticked: closed, nothing carries it back")
}

// A setting an account type declares as a protocol switch closes the
// protocol when it is false, whatever the plugin and the field are called,
// while the generation protocol stays open, across the account view, the
// directory snapshots, the group counts and the converting accounts.
func TestAccountProtocolSwitch(t *testing.T) {
	for _, tc := range []struct{ plugin, typ, field string }{
		{"anthropic", "apikey", "count_tokens"},
		{"relay", "relay_key", "forward_counts"},
	} {
		t.Run(tc.plugin, func(t *testing.T) { testProtocolSwitch(t, tc.plugin, tc.typ, tc.field) })
	}
}

const countTokens = "anthropic.count_tokens"

func testProtocolSwitch(t *testing.T, plugin, typ, field string) {
	e := setup(t)
	ctx := context.Background()
	group := testutil.InsertGroup(t, e.db, "count-switch")

	create := func(name string, creds map[string]any) (int64, map[string]any) {
		creds["api_key"] = "sk-good-key-123"
		code, out := e.do("POST", "/accounts", map[string]any{"name": name, "plugin_key": plugin, "type": typ,
			"group_ids": []int64{group}, "credentials": creds, "extra_protocols": []string{"openai.chat"}})
		require.Equal(t, 201, code, fmt.Sprint(out))
		return int64(data(out)["id"].(float64)), data(out)
	}
	served := func(d map[string]any) []string {
		var out []string
		for _, item := range d["served_protocols"].([]any) {
			out = append(out, item.(map[string]any)["protocol"].(string))
		}
		return out
	}
	// closed is what the scheduler sees: the group's snapshot, the account's.
	closed := func(id int64) bool {
		t.Helper()
		refs, err := e.svc.Candidates(ctx, group, nil)
		require.NoError(t, err)
		i := slices.IndexFunc(refs, func(r core.AccountRef) bool { return r.ID == id })
		require.GreaterOrEqual(t, i, 0)
		acc, err := e.svc.Load(ctx, id)
		require.NoError(t, err)
		require.Equal(t, acc.ProtocolRules, refs[i].ProtocolRules)
		_, ok := refs[i].ProtocolRules.Serves("claude-sonnet-4-6", "anthropic.messages", false)
		require.True(t, ok)
		reason, ok := refs[i].ProtocolRules.Serves("claude-sonnet-4-6", countTokens, false)
		require.Equal(t, !ok, reason == core.SchedProtocolClosed)
		return !ok
	}
	counted := func() int {
		gp, err := e.svc.GroupServedProtocols(ctx, []int64{group})
		require.NoError(t, err)
		i := slices.IndexFunc(gp[group], func(p core.GroupServedProtocol) bool { return p.Protocol == countTokens })
		if i < 0 {
			return 0
		}
		return gp[group][i].Accounts
	}

	offID, off := create("off", map[string]any{field: false})
	onID, on := create("on", map[string]any{field: true})
	absentID, absent := create("absent", map[string]any{})
	require.NotContains(t, served(off), countTokens)
	require.Contains(t, served(off), "anthropic.messages")
	require.Contains(t, served(on), countTokens)
	require.Contains(t, served(absent), countTokens)
	require.Equal(t, []bool{true, false, false}, []bool{closed(offID), closed(onID), closed(absentID)})
	require.Equal(t, 2, counted())

	// The accounts of a protocol are judged by the same binding.
	var rows []convertingRow
	require.NoError(t, convertingAccounts(store.G(ctx, e.db.Gorm), e.gen).Find(&rows).Error)
	require.Len(t, rows, 3)
	for _, r := range rows {
		require.Equal(t, r.ID == offID, slices.Contains(r.binding(e.gen).closed, countTokens))
		if r.ID == absentID {
			require.Nil(t, r.Settings, "an account without a switch sends no settings")
		}
	}

	// Turning it back on drops the snapshots at once.
	code, out := e.do("PATCH", fmt.Sprintf("/accounts/%d", offID), map[string]any{
		"credentials": map[string]any{"api_key": "****", field: true}})
	require.Equal(t, 200, code, fmt.Sprint(out))
	require.Contains(t, served(data(out)), countTokens)
	require.False(t, closed(offID))
	require.Equal(t, 3, counted())
}

// The cached snapshots follow the declaration of the plugin generation: a
// plugin that starts (or stops) declaring a switch changes what its accounts
// serve at once, without the accounts being saved again.
func TestProtocolSwitchFollowsGeneration(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	group := testutil.InsertGroup(t, e.db, "switch-generation")
	declaring, silent := e.gen, testGen(e.plat)
	silent.types[0].Type.Platforms[0].ProtocolSwitches = nil
	e.reg.publish(silent)
	code, out := e.do("POST", "/accounts", map[string]any{"name": "off", "plugin_key": "anthropic", "type": "apikey",
		"group_ids": []int64{group}, "credentials": map[string]any{"api_key": "sk-good-key-123", "count_tokens": false}})
	require.Equal(t, 201, code, fmt.Sprint(out))
	id := int64(data(out)["id"].(float64))
	serves := func() []bool {
		refs, err := e.svc.Candidates(ctx, group, nil)
		require.NoError(t, err)
		require.Len(t, refs, 1)
		acc, err := e.svc.Load(ctx, id)
		require.NoError(t, err)
		_, group := refs[0].ProtocolRules.Serves("m", countTokens, false)
		_, account := acc.ProtocolRules.Serves("m", countTokens, false)
		return []bool{group, account}
	}
	require.Equal(t, []bool{true, true}, serves())
	e.reg.publish(declaring)
	require.Equal(t, []bool{false, false}, serves())
	e.reg.publish(silent)
	require.Equal(t, []bool{true, true}, serves())
}
