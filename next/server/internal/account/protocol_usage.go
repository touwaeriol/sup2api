package account

import (
	"cmp"
	"context"
	"slices"
	"strconv"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/core"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/perm"
	"github.com/Sub2API-Devs/sup2api/next/server/internal/store"
)

// Who uses the conversions of a protocol (design #25 §H.3): the accounts
// opening a protocol their type does not declare, counted for the protocols
// page and the review of an install (core.ProtocolUsage), and listed in the
// caller's scope (GET /protocols/:protocol/accounts).

var _ core.ProtocolUsage = (*Service)(nil)

// sourceDeclared is ProtocolAccount.Source of an account whose type
// declares the protocol.
const sourceDeclared = "declared"

// convertingRow is an account as its conversions are judged.
type convertingRow struct {
	ID   int64  `gorm:"column:id"`
	Name string `gorm:"column:name"`
	BindingColumns
}

// convertingAccounts selects the accounts (as a) that may open a protocol
// through a conversion: those with extra protocols or model rules, by id.
// g is the generation their bindings are built under.
func convertingAccounts(db *gorm.DB, g core.Generation) *gorm.DB {
	return db.Table("accounts a").
		Select("a.id, a.name, a.plugin_key, a.type, a.models, a.protocols, a.extra_protocols, a.model_protocols, "+switchSettings+" AS settings", switchFields(g)).
		Where("a.deleted_at IS NULL AND (a.extra_protocols <> '{}' OR a.model_protocols <> '[]'::jsonb)").
		Order("a.id")
}

// typeCache keeps what the account types of a generation serve.
type typeCache struct {
	s      *Service
	g      core.Generation
	served map[core.AccountTypeKey][]typeProtocol
}

func (s *Service) newTypeCache() *typeCache {
	return &typeCache{s: s, g: s.gen(), served: map[core.AccountTypeKey][]typeProtocol{}}
}

// of returns the protocols the type of an account serves; nil when the
// type is not registered.
func (c *typeCache) of(pluginKey, typ string) []typeProtocol {
	k := core.AccountTypeKey{PluginKey: pluginKey, Type: typ}
	served, ok := c.served[k]
	if !ok && c.g != nil {
		if bt, found := c.g.AccountType(pluginKey, typ); found {
			served = typeProtocols(c.g, bt, c.s.d.Converters)
		}
		c.served[k] = served
	}
	return served
}

// converted lists the protocols account r opens through a conversion: the
// converted protocols it serves, then its stale extra protocols.
func (c *typeCache) converted(r convertingRow) []ServedProtocol {
	served, b := c.of(r.PluginKey, r.Type), r.binding(c.g)
	out := slices.DeleteFunc(b.servedProtocols(served), func(sp ServedProtocol) bool { return !sp.cross() })
	return append(out, b.staleProtocols(served)...)
}

// ProtocolAccounts implements core.ProtocolUsage.
func (s *Service) ProtocolAccounts(ctx context.Context) (map[string]core.ProtocolAccounts, error) {
	types := s.newTypeCache()
	var rows []convertingRow
	if err := convertingAccounts(store.G(ctx, s.d.DB.Gorm), types.g).Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string]core.ProtocolAccounts{}
	for _, r := range rows {
		for _, sp := range types.converted(r) {
			n := out[sp.Protocol]
			switch {
			case sp.Stale:
				n.Stale++
			case sp.Source == sourceExtra:
				n.Extra++
			default:
				n.ModelRule++
			}
			out[sp.Protocol] = n
		}
	}
	return out, nil
}

// ConverterImpact implements core.ProtocolUsage: the ids of the endpoints
// speaking the protocol and the accounts serving it through a conversion
// now, by account type in the order of plugin and type.
func (s *Service) ConverterImpact(ctx context.Context, protocol string) (core.ConverterImpact, error) {
	out := core.ConverterImpact{Endpoints: []string{}, AccountTypes: []core.ConverterImpactType{}}
	types := s.newTypeCache()
	if types.g == nil {
		return out, nil
	}
	for _, e := range types.g.Endpoints() {
		if e.Endpoint.Protocol == protocol && !slices.Contains(out.Endpoints, e.Endpoint.ID) {
			out.Endpoints = append(out.Endpoints, e.Endpoint.ID)
		}
	}
	var rows []convertingRow
	if err := convertingAccounts(store.G(ctx, s.d.DB.Gorm), types.g).Find(&rows).Error; err != nil {
		return out, err
	}
	at := map[core.AccountTypeKey]int{}
	for _, r := range rows {
		if !slices.ContainsFunc(types.converted(r), func(sp ServedProtocol) bool { return sp.Protocol == protocol && !sp.Stale }) {
			continue
		}
		out.Accounts++
		k := core.AccountTypeKey{PluginKey: r.PluginKey, Type: r.Type}
		i, ok := at[k]
		if !ok {
			i, at[k] = len(out.AccountTypes), len(out.AccountTypes)
			out.AccountTypes = append(out.AccountTypes, core.ConverterImpactType{PluginKey: r.PluginKey, Type: r.Type, Label: types.label(r.PluginKey, r.Type)})
		}
		out.AccountTypes[i].Accounts++
	}
	slices.SortFunc(out.AccountTypes, func(a, b core.ConverterImpactType) int {
		return cmp.Or(cmp.Compare(a.PluginKey, b.PluginKey), cmp.Compare(a.Type, b.Type))
	})
	return out, nil
}

// label is the label of an account type, empty when it is not registered.
func (c *typeCache) label(pluginKey, typ string) core.LocalizedText {
	if c.g == nil {
		return core.LocalizedText{}
	}
	bt, ok := c.g.AccountType(pluginKey, typ)
	if !ok {
		return core.LocalizedText{}
	}
	return core.LocalizedText(bt.Type.Label)
}

// ProtocolAccount is an account of GET /protocols/:protocol/accounts.
type ProtocolAccount struct {
	ID        int64                  `json:"id"`
	Name      string                 `json:"name"`
	PluginKey string                 `json:"plugin_key"`
	Type      string                 `json:"type"`
	TypeLabel manifest.LocalizedText `json:"type_label"`
	// Source is "extra" (extra_protocols opens the protocol),
	// "model_rule" (only model_protocols entries do) or "declared" (the
	// account's type declares it, side=outbound).
	Source string `json:"source"`
	// Models is the number of models a model rule opens the protocol for;
	// null for any other source.
	Models *int `json:"models"`
	// Stale: in extra_protocols, but no conversion serves it now.
	Stale bool `json:"stale"`
}

// protocolAccounts serves GET /protocols/:protocol/accounts, in the
// caller's account:read scope. side=inbound (the default) lists the
// accounts opening the protocol through a conversion, stale=true only
// those no conversion serves now; side=outbound those whose type declares
// it. Paged as GET /accounts; the answer is {items, total}.
func (s *Service) protocolAccounts(c *gin.Context) {
	ctx := c.Request.Context()
	protocol := c.Param("protocol")
	scope, err := s.scopeOf(ctx, perm.AccountRead)
	if err != nil {
		httpapi.Fail(c, err)
		return
	}
	types := s.newTypeCache()
	var rows []convertingRow
	db := store.G(ctx, s.d.DB.Gorm)
	list := convertingAccounts(db, types.g)
	if c.Query("side") == "outbound" {
		list = declaringAccounts(db, types.g, protocol)
	}
	if err := list.Scopes(core.AccountRows().Scope(scope)).Find(&rows).Error; err != nil {
		httpapi.Fail(c, err)
		return
	}
	onlyStale, _ := strconv.ParseBool(c.Query("stale"))
	items := []ProtocolAccount{}
	for _, r := range rows {
		if a, ok := types.protocolAccount(r, protocol, c.Query("side") == "outbound"); ok && (a.Stale || !onlyStale) {
			items = append(items, a)
		}
	}
	page, size := httpapi.Pagination(c)
	total := len(items)
	from := min((page-1)*size, total)
	httpapi.OK(c, gin.H{"items": items[from:min(from+size, total)], "total": total})
}

// declaringAccounts selects the accounts (as a) of the types of g that
// declare protocol, by id.
func declaringAccounts(db *gorm.DB, g core.Generation, protocol string) *gorm.DB {
	var plugins, types []string
	if g != nil {
		for _, bt := range g.AccountTypes() {
			if core.DeclaresProtocol(g, bt, protocol) {
				plugins, types = append(plugins, bt.Plugin.Key), append(types, bt.Type.ID)
			}
		}
	}
	return db.Table("accounts a").
		Select("a.id, a.name, a.plugin_key, a.type").
		Where("a.deleted_at IS NULL AND (a.plugin_key, a.type) IN (SELECT * FROM unnest(?::text[], ?::text[]))", store.Strings(plugins), store.Strings(types)).
		Order("a.id")
}

// protocolAccount is how account r stands to protocol: of a type declaring
// it (declared), or opening it through a conversion; false when neither.
func (c *typeCache) protocolAccount(r convertingRow, protocol string, declared bool) (ProtocolAccount, bool) {
	a := ProtocolAccount{ID: r.ID, Name: r.Name, PluginKey: r.PluginKey, Type: r.Type, TypeLabel: manifest.LocalizedText(c.label(r.PluginKey, r.Type)), Source: sourceDeclared}
	if declared {
		return a, true
	}
	for _, sp := range c.converted(r) {
		if sp.Protocol != protocol {
			continue
		}
		a.Source, a.Stale = sp.Source, sp.Stale
		if sp.Source == sourceModelRule {
			n := len(sp.Models)
			a.Models = &n
		}
		return a, true
	}
	return a, false
}
