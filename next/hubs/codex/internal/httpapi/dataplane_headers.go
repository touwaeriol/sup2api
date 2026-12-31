package httpapi

import (
	"cmp"
	"context"
	"net/http"
	"strings"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
)

// extractDataplaneHeaders splits the request headers into those the simulated client may use and the context the
// calling gateway sent in X-Codex-Hub-*. Claims about the downstream caller only count with a valid gateway signature.
func (s *Server) extractDataplaneHeaders(ctx context.Context, h http.Header, p *authz.Principal) (map[string]string, engine.RelayMeta, string, bool) {
	id := identity.CodexIdentity
	hubPrefix := strings.ToLower(id.HeaderPrefix)
	clean := make(map[string]string, len(h))
	for k, vals := range h {
		lower := strings.ToLower(strings.TrimSpace(k))
		if len(vals) == 0 || lower == "" || ownRequestHeaders[lower] || hubcore.IsHopByHopHeader(lower) ||
			strings.HasPrefix(lower, "x-sub2api-") || strings.HasPrefix(lower, hubPrefix) {
			continue
		}
		clean[k] = strings.Join(vals, ", ")
	}

	get := func(name string) string { return strings.TrimSpace(h.Get(name)) }
	claims := s.gwSig.Enforce(ctx, h, p, hubhttp.ParseCallerClaims(id, h))
	meta := engine.RelayMeta{
		ClientProtocol:     get(id.HeaderClientProtocol()),
		UpstreamModel:      get(id.HeaderUpstreamModel()),
		Endpoint:           get(id.HeaderEndpoint()),
		RequestID:          cmp.Or(get(id.HeaderRequestID()), get("X-Request-Id")),
		UserID:             claims.UserID,
		APIKeyID:           claims.APIKeyID,
		SessionFingerprint: claims.SessionFingerprint,
	}
	isProbe := claims.IsProbe ||
		strings.HasPrefix(strings.TrimSpace(meta.SessionFingerprint), "probe-") ||
		(claims.UserID == 0 && claims.APIKeyID == 0 && strings.HasPrefix(strings.TrimSpace(meta.RequestID), "probe-"))
	meta.IsProbe = isProbe
	if isProbe {
		meta.SessionFingerprint = normalizeProbeFingerprint(meta.SessionFingerprint)
	} else if meta.APIKeyID == 0 && p != nil && p.APIKeyID > 0 {
		meta.APIKeyID = p.APIKeyID
	}
	return clean, meta, get(id.Header("WS-Init")), isProbe
}
