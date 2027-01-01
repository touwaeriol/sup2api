package httpapi

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/config"
	"github.com/Sub2API-Devs/sup2api/next/subhub/hubcore"
	"github.com/Sub2API-Devs/sup2api/next/subhub/store"
)

const healthCheckTimeout = 3 * time.Second

// NewRouter returns a Gin engine with panic recovery and SecurityHeaders. Nil trustedProxies trusts loopback only.
// backendPrefixes are the Hub's own API paths next to /api and /v1, such as /v1beta: they are no pages either, so
// their answers are not cached and an unknown path below them is answered with 404 instead of the console.
func NewRouter(trustedProxies []string, backendPrefixes ...string) (*gin.Engine, error) {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	if trustedProxies == nil {
		trustedProxies = []string{"127.0.0.1", "::1"}
	}
	if err := r.SetTrustedProxies(trustedProxies); err != nil {
		return nil, fmt.Errorf("httpapi: invalid TrustedProxies: %w", err)
	}
	r.Use(gin.Recovery(), SecurityHeaders(backendPrefixes...), refuseUnknownAPI(backendPrefixes))
	return r, nil
}

// SecurityHeaders sets the standard browser protection headers and forbids caching the answers of /api, /v1
// and backendPrefixes.
func SecurityHeaders(backendPrefixes ...string) gin.HandlerFunc {
	return func(c *gin.Context) {
		hdr := c.Writer.Header()
		hdr.Set("X-Content-Type-Options", "nosniff")
		hdr.Set("X-Frame-Options", "DENY")
		hdr.Set("Referrer-Policy", "no-referrer")
		if isBelow(c.Request.URL.Path, "/api", "/v1") || isBelow(c.Request.URL.Path, backendPrefixes...) {
			hdr.Set("Cache-Control", "no-store")
		}
		c.Next()
	}
}

func isBelow(path string, prefixes ...string) bool {
	return slices.ContainsFunc(prefixes, func(prefix string) bool { return path == prefix || strings.HasPrefix(path, prefix+"/") })
}

// refuseUnknownAPI answers requests below prefixes that no route takes. The console's own handler knows /api and /v1.
func refuseUnknownAPI(prefixes []string) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.FullPath() == "" && isBelow(c.Request.URL.Path, prefixes...) {
			RespondError(c, http.StatusNotFound, "not_found", "route not found")
			c.Abort()
		}
	}
}

// Pinger is a dependency whose reachability /healthz reports.
type Pinger interface {
	Ping(ctx context.Context) error
}

// Healthz answers 200 when the database, Valkey and the transport bridge are all usable, else 503. A Hub without a
// bridge passes nil for bridgeHealthy.
func Healthz(db, valkey Pinger, bridgeHealthy func() bool) gin.HandlerFunc {
	return func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), healthCheckTimeout)
		defer cancel()
		dbOK := db.Ping(ctx) == nil
		vkOK := valkey.Ping(ctx) == nil
		brOK := bridgeHealthy == nil || bridgeHealthy()
		httpStatus, state := http.StatusOK, "ok"
		if !dbOK || !vkOK || !brOK {
			httpStatus, state = http.StatusServiceUnavailable, "unhealthy"
		}
		c.JSON(httpStatus, gin.H{"status": state, "bridge_healthy": brOK, "db_healthy": dbOK, "valkey_healthy": vkOK, "revision": hubcore.Revision})
	}
}

// StoreUserChecker resolves the live role and status of console users from st.
func StoreUserChecker(st *store.BaseStore) authz.UserChecker {
	return func(ctx context.Context, userID int64) (string, bool, error) {
		u, err := st.GetUserByID(ctx, userID)
		if err != nil {
			return "", false, err
		}
		return u.Role, strings.EqualFold(strings.TrimSpace(u.Status), store.StatusActive), nil
	}
}

// BootstrapStore brings a freshly opened store into service: connectivity, migrations, default RBAC rules, the first
// console user and the admin key given in the environment.
func BootstrapStore(ctx context.Context, st *store.BaseStore, cfg *config.Config, log *slog.Logger) error {
	if err := st.Ping(ctx); err != nil {
		return hubcore.WrapConnError("database ping failed", err, cfg.DatabaseURL)
	}
	if err := st.Migrate(ctx); err != nil {
		return err
	}
	if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
		return err
	}
	if err := st.EnsureBootstrapAdmin(ctx, cfg.AdminUsername, cfg.AdminPassword); err != nil {
		return err
	}
	if cfg.BootstrapAdminAPIKey == "" {
		return nil
	}
	view, _, err := st.CreateAdminAPIKey(ctx, store.BootstrapAdminKeyName, cfg.BootstrapAdminAPIKey)
	if err != nil {
		return err
	}
	log.Info(cfg.Identity().ServiceName+" bootstrap admin API key ensured", "id", view.ID, "key_prefix", view.KeyPrefix)
	return nil
}
