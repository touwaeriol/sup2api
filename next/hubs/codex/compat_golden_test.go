package codexhub_test

// Everything codex-hub 0.9.7 left in databases, Valkey, environments and deployed plugins must keep working. The
// values below and in testdata/codex_hub_0.9.7.json come from that version: a failing test means the change breaks an
// existing deployment, so fix the code and never the expectation.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/coder/websocket"
	"gorm.io/gorm"

	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/bridge/bridgetest"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/clibin"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/config"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/engine"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/httpapi"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/identity"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/migrations"
	"github.com/Sub2API-Devs/sup2api/next/hubs/codex/internal/store"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pgdb/pgdbtool"
	"github.com/Sub2API-Devs/sup2api/next/sdk/testpg"
	"github.com/Sub2API-Devs/sup2api/next/subhub/authz"
	"github.com/Sub2API-Devs/sup2api/next/subhub/crypto"
	hubhttp "github.com/Sub2API-Devs/sup2api/next/subhub/httpapi"
	subhubstore "github.com/Sub2API-Devs/sup2api/next/subhub/store"
	"github.com/Sub2API-Devs/sup2api/next/subhub/valkey"
)

//go:embed testdata/codex_hub_0.9.7.json
var goldenJSON []byte

type goldenSettings struct {
	Submitted string `json:"submitted"`
	Stored    string `json:"stored"`
	Answer    string `json:"answer"`
}

type goldenData struct {
	MasterKeys  []string   `json:"master_keys"`
	Ciphertexts [][]string `json:"ciphertexts"` // per master key, in the order of goldenAADs
	Deployment  struct {
		MasterKey  string           `json:"master_key"`
		AccountKey string           `json:"account_key"`
		AdminKey   string           `json:"admin_key"`
		Accounts   map[string]any   `json:"gpt_accounts"`
		APIKeys    []map[string]any `json:"api_keys"`
	} `json:"deployment"`
	Settings        []goldenSettings `json:"settings"`
	InvalidSettings []goldenSettings `json:"invalid_settings"`
}

func loadGolden(t *testing.T) goldenData {
	t.Helper()
	var g goldenData
	if err := json.Unmarshal(goldenJSON, &g); err != nil {
		t.Fatal(err)
	}
	return g
}

var goldenAADs = []string{
	"codex_hub:gpt_accounts:42:credentials",
	"codex_hub:gpt_accounts:42:proxy",
	"codex_hub:api_keys:9:account:42:key",
	"codex_hub:gpt_accounts:credentials",
	"codex_hub:gpt_accounts:proxy",
	"codex_hub:api_keys:key",
	"codex_hub:oauth:codex:sid-golden",
}

func randomBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// 1. Master key derivation and ciphertext AADs.

func TestGoldenMasterKeysOpenStoredCiphertexts(t *testing.T) {
	g := loadGolden(t)
	aad := crypto.AADBuilderFor(identity.CodexIdentity)
	built := [][]byte{
		aad.AccountCredentials(42), aad.AccountProxy(42), aad.AccountAPIKey(9, 42),
		aad.LegacyAccountCredentials(), aad.LegacyAccountProxy(), aad.LegacyAPIKey(),
		aad.OAuthSession("codex", "sid-golden"),
	}
	for i, want := range goldenAADs {
		if string(built[i]) != want {
			t.Errorf("AAD = %q, want %q", built[i], want)
		}
	}
	if len(g.MasterKeys) != 3 || len(g.Ciphertexts) != 3 {
		t.Fatalf("golden data has %d keys and %d rows, want the hex, base64 and passphrase forms", len(g.MasterKeys), len(g.Ciphertexts))
	}
	for k, masterKey := range g.MasterKeys {
		c, err := crypto.NewCipher(masterKey)
		if err != nil {
			t.Fatal(err)
		}
		for i, name := range goldenAADs {
			sealed, err := hex.DecodeString(g.Ciphertexts[k][i])
			if err != nil {
				t.Fatal(err)
			}
			if plain, err := c.Decrypt(sealed, built[i]); err != nil || string(plain) != "golden:"+name {
				t.Errorf("master key %d, %s: Decrypt = %q, %v", k, name, plain, err)
			}
			if _, err := c.Decrypt(sealed, built[(i+1)%len(built)]); err == nil {
				t.Errorf("master key %d: %s opened with another AAD", k, name)
			}
		}
		sealed, _ := hex.DecodeString(g.Ciphertexts[k][6])
		stored := []byte("enc:v1:" + base64.RawURLEncoding.EncodeToString(sealed))
		if plain, err := crypto.NewOAuthSessionSealer(c, aad).Unseal("codex", "sid-golden", stored); err != nil || string(plain) != "golden:"+goldenAADs[6] {
			t.Errorf("master key %d: OAuth session in Valkey = %q, %v", k, plain, err)
		}
	}
}

// openGoldenStore opens a store on a fresh schema of the test database and migrates it.
func openGoldenStore(t *testing.T, masterKey string) *store.Store {
	t.Helper()
	c, err := crypto.NewCipher(masterKey)
	if err != nil {
		t.Fatal(err)
	}
	schema := "cxhub_golden_" + hex.EncodeToString(randomBytes(t, 6))
	st, err := store.Open(store.Options{DatabaseURL: testpg.URL(t), Schema: schema, MaxConns: 4, Cipher: c})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = pgdbtool.DropSchema(context.Background(), st.DB(), schema)
		_ = st.Close()
	})
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatal(err)
	}
	return st
}

// insertDeployment writes the rows of the golden deployment as they are.
func insertDeployment(t *testing.T, db *gorm.DB, g goldenData) {
	t.Helper()
	insert := func(table string, row map[string]any) {
		values := maps.Clone(row)
		for column, v := range values {
			if s, ok := v.(string); ok && strings.HasSuffix(column, "_enc") {
				raw, err := hex.DecodeString(strings.TrimPrefix(s, `\x`))
				if err != nil {
					t.Fatal(err)
				}
				values[column] = raw
			}
		}
		if err := db.Table(table).Create(values).Error; err != nil {
			t.Fatalf("insert into %s: %v", table, err)
		}
	}
	insert("gpt_accounts", g.Deployment.Accounts)
	for _, row := range g.Deployment.APIKeys {
		insert("api_keys", row)
	}
}

type sealedColumns struct{ CredentialsEnc, ProxyEnc, KeyEnc []byte }

func readSealed(t *testing.T, db *gorm.DB) (s sealedColumns) {
	t.Helper()
	if err := db.Table("gpt_accounts").Where("id = 1").Select("credentials_enc, proxy_enc").Take(&s).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Table("api_keys").Where("id = 1").Select("key_enc").Take(&s).Error; err != nil {
		t.Fatal(err)
	}
	return s
}

func TestGoldenDeployedRowsAreReadAndLegacyAADsUpgraded(t *testing.T) {
	g := loadGolden(t)
	st := openGoldenStore(t, g.Deployment.MasterKey)
	ctx := t.Context()
	insertDeployment(t, st.DB(), g)

	check := func(when string) {
		t.Helper()
		run, err := st.GetAccountRuntimeByID(ctx, 1)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if run.Tokens.RefreshToken != "rt_initial_keep" || !strings.HasSuffix(run.Tokens.AccessToken, ".sig") ||
			run.ProxyURL != "http://user:pw@203.0.113.7:8080" {
			t.Fatalf("%s: runtime account = %+v", when, run)
		}
		if key, err := st.RevealAccountAPIKey(ctx, 1); err != nil || key != g.Deployment.AccountKey {
			t.Fatalf("%s: account key = %q, %v", when, key, err)
		}
		for _, raw := range []string{g.Deployment.AccountKey, g.Deployment.AdminKey} {
			if _, err := st.ResolveAPIKey(ctx, raw); err != nil {
				t.Fatalf("%s: a deployed key is unknown: %v", when, err)
			}
		}
	}
	check("as deployed")
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check("after a restart")

	// Rows from before row-bound AADs: same plaintext, sealed under the table-wide names.
	c := st.Cipher()
	reseal := func(sealed []byte, from, to string) []byte {
		t.Helper()
		plain, err := c.Decrypt(sealed, []byte(from))
		if err != nil {
			t.Fatalf("open under %s: %v", from, err)
		}
		out, err := c.Encrypt(plain, []byte(to))
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	const (
		credentials, proxy, key = "codex_hub:gpt_accounts:1:credentials", "codex_hub:gpt_accounts:1:proxy", "codex_hub:api_keys:1:account:1:key"
		oldCreds, oldProxy      = "codex_hub:gpt_accounts:credentials", "codex_hub:gpt_accounts:proxy"
		oldKey                  = "codex_hub:api_keys:key"
	)
	cur := readSealed(t, st.DB())
	if err := st.DB().Table("gpt_accounts").Where("id = 1").Updates(map[string]any{
		"credentials_enc": reseal(cur.CredentialsEnc, credentials, oldCreds),
		"proxy_enc":       reseal(cur.ProxyEnc, proxy, oldProxy),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.DB().Table("api_keys").Where("id = 1").Update("key_enc", reseal(cur.KeyEnc, key, oldKey)).Error; err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	upgraded := readSealed(t, st.DB())
	reseal(upgraded.CredentialsEnc, credentials, oldCreds) // fails the test unless bound to the row
	reseal(upgraded.ProxyEnc, proxy, oldProxy)
	reseal(upgraded.KeyEnc, key, oldKey)
	check("after the AAD upgrade")
}

// 2. PostgreSQL schema, migration lock and files.

func TestGoldenMigrationFiles(t *testing.T) {
	want := map[string]string{
		"0001_init.sql":                           "90f6e6c23c4432cd63f20949642dff35c2966685168c58b4c073c53b61c2e9b4",
		"0002_account_parity_fields.sql":          "fa2829e3f359703afb5ec1df45bd93970338277e9b36caa47d5e174eb162a5ed",
		"0003_remove_disabled_account_status.sql": "a042d54dc5886ae5829c8a7c84fa0166989659367cd3059dedb3e13735203d91",
	}
	files, err := subhubstore.LoadMigrations(migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for i, f := range files {
		sum := sha256.Sum256([]byte(f.SQL))
		if _, deployed := want[f.Version]; deployed {
			got[f.Version] = hex.EncodeToString(sum[:])
		} else if i < len(want) {
			t.Errorf("%s sorts before a deployed migration", f.Version)
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("deployed migrations = %v, want %v", got, want)
	}
}

func TestGoldenDatabaseSchema(t *testing.T) {
	st := openGoldenStore(t, "golden synthetic passphrase")
	want := map[string]string{
		"api_keys":    "account_id created_at id key_enc key_hash key_prefix kind last_used_at name status updated_at",
		"casbin_rule": "id ptype v0 v1 v2 v3 v4 v5",
		"gpt_accounts": "auth_type auto_credits_mode auto_reset_days auto_reset_mode auto_reset_threshold_dir chatgpt_account_id " +
			"created_at credentials_enc credits_balance credits_has_credits credits_unlimited email id installation_id last_error " +
			"last_error_at last_used_at name originator pin_user_agent_version plan_type proxy_display proxy_enc quota_5h_percent " +
			"quota_5h_reset_at quota_7d_percent quota_7d_reset_at reset_credits_available reset_credits_updated_at status " +
			"status_reason subscription_active_until subscription_verified_at token_expires_at total_requests updated_at user_agent",
		"hub_settings":      "id settings_json updated_at",
		"schema_migrations": "applied_at version",
		"users":             "created_at id password_hash role status updated_at username",
	}
	var rows []struct{ TableName, ColumnName string }
	err := st.DB().Table("information_schema.columns").Where("table_schema = ?", st.Schema()).
		Select("table_name, column_name").Order("table_name, column_name").Scan(&rows).Error
	if err != nil {
		t.Fatal(err)
	}
	columns := map[string][]string{}
	for _, r := range rows {
		columns[r.TableName] = append(columns[r.TableName], r.ColumnName)
	}
	got := map[string]string{}
	for table, names := range columns {
		slices.Sort(names)
		got[table] = strings.Join(names, " ")
	}
	if !maps.Equal(got, want) {
		t.Fatalf("schema = %v\nwant %v", got, want)
	}

	def, err := store.Open(store.Options{DatabaseURL: testpg.URL(t), Cipher: st.Cipher()})
	if err != nil {
		t.Fatal(err)
	}
	defer def.Close()
	if def.Schema() != "codex_hub" {
		t.Errorf("default schema = %q, want codex_hub", def.Schema())
	}
}

// An old and a new process starting together must exclude each other, which takes the same lock name.
func TestGoldenMigrationLock(t *testing.T) {
	st := openGoldenStore(t, "golden synthetic passphrase")
	err := st.DB().WithContext(t.Context()).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SELECT pg_advisory_xact_lock(hashtext('codex_hub_migrate'))").Error; err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
		defer cancel()
		if err := st.Migrate(ctx); err == nil {
			t.Error("Migrate ran while another process held codex_hub_migrate")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("Migrate after the lock was released: %v", err)
	}
}

// 3. Valkey.

func TestGoldenValkeyKeys(t *testing.T) {
	mr := miniredis.RunT(t)
	vk, err := valkey.OpenFromConfig(goldenConfig(t, map[string]string{"REDIS_URL": "redis://" + mr.Addr()}).Config)
	if err != nil {
		t.Fatal(err)
	}
	defer vk.Close()
	ctx := t.Context()
	token, err := vk.CreateSession(ctx, 1, "admin", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	locked, err := vk.AcquireLock(ctx, "oauth:codex:sid-1", "owner", time.Minute)
	if err != nil || !locked {
		t.Fatalf("AcquireLock = %v, %v", locked, err)
	}
	for _, err := range []error{
		vk.SetCachedAPIKey(ctx, "cxh_ak_golden", valkey.CachedAPIKey{ID: 1, Status: "active"}, time.Minute),
		vk.SaveOAuthSession(ctx, "device", "sid-1", []byte("x"), time.Minute),
		vk.RecordLoginFailure(ctx, "203.0.113.9", "Admin", time.Minute),
		vk.EngineKVSet(ctx, "telemetry", "cli:pool:1", []byte("x"), time.Minute),
		vk.AcquireSingletonLease(ctx, "instance", time.Minute),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"codex_hub:singleton_lease",
		"cxhub:ak:" + sha256Hex("cxh_ak_golden"),
		"cxhub:kv:telemetry:cli:pool:1",
		"cxhub:lock:oauth:codex:sid-1",
		"cxhub:oauth:device:sid-1",
		"cxhub:rl:login:ip:" + sha256Hex("203.0.113.9"),
		"cxhub:rl:login:user:" + sha256Hex("203.0.113.9\x00admin"),
		"cxhub:sess:" + sha256Hex(token),
	}
	slices.Sort(want)
	if got := mr.DB(1).Keys(); !slices.Equal(got, want) {
		t.Fatalf("keys in database 1:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if other := mr.DB(0).Keys(); len(other) != 0 {
		t.Errorf("keys in database 0: %v", other)
	}
}

// 4. Token prefixes.

func TestGoldenTokenPrefixes(t *testing.T) {
	prefixes := crypto.KeyPrefixesFor(identity.CodexIdentity)
	for kind, pattern := range map[string]string{
		crypto.KeyKindAdmin:   `^cxh_adm_[0-9a-f]{48}$`,
		crypto.KeyKindAccount: `^cxh_ak_[0-9a-f]{48}$`,
	} {
		raw, _, hash, err := crypto.GenerateAPIKey(prefixes, kind)
		if err != nil || !regexp.MustCompile(pattern).MatchString(raw) || hash != sha256Hex(raw) {
			t.Errorf("%s key = %q, hash %s, %v", kind, raw, hash, err)
		}
	}
	raw, hash, err := crypto.GenerateSessionToken(identity.CodexIdentity.SessionTokenPrefix())
	if err != nil || !regexp.MustCompile(`^s2h_[0-9a-f]{48}$`).MatchString(raw) || hash != sha256Hex(raw) {
		t.Errorf("session token = %q, hash %s, %v", raw, hash, err)
	}
}

// 5. Protocol headers and gateway signatures.

func TestGoldenHeaderNames(t *testing.T) {
	id := identity.CodexIdentity
	for want, got := range map[string]string{
		"X-Codex-Hub-Gateway-Sig":         id.HeaderGatewaySig(),
		"X-Codex-Hub-Gateway-Sig-V2":      id.HeaderGatewaySigV2(),
		"X-Codex-Hub-Verify-Key-Hash":     id.HeaderVerifyKeyHash(),
		"X-Codex-Hub-Request-Id":          id.HeaderRequestID(),
		"X-Codex-Hub-Client-Protocol":     id.HeaderClientProtocol(),
		"X-Codex-Hub-Session-FP":          id.HeaderSessionFingerprint(),
		"X-Codex-Hub-Session-Fingerprint": id.HeaderSessionFingerprintLong(),
		"X-Codex-Hub-Upstream-Model":      id.HeaderUpstreamModel(),
		"X-Codex-Hub-Endpoint":            id.HeaderEndpoint(),
		"X-Codex-Hub-Api-Key-Id":          id.HeaderAPIKeyID(),
		"X-Codex-Hub-User-Id":             id.HeaderUserID(),
		"X-Codex-Hub-Is-Probe":            id.HeaderIsProbe(),
		"X-Codex-Hub-Account-Id":          id.HeaderAccountID(),
		"X-Codex-Hub-Rate-Limit-Shield":   engine.HeaderRateLimitShield,
	} {
		if got != want {
			t.Errorf("header = %q, want %q", got, want)
		}
	}

	// Names written out in the sources: the usage metadata deployed plugins read, and nothing of a newer protocol.
	// Lowercase x-codex-hub-* names only appear in the lists of headers kept away from the upstream.
	literal := regexp.MustCompile(`"(X-Codex-Hub-[\w-]*|(?i:X-SubHub)-[\w-]*)"|\.Header\("(WS-Init)"\)`)
	found := map[string]bool{}
	for _, root := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(root, func(file string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
				return err
			}
			src, err := os.ReadFile(file)
			for _, m := range literal.FindAllStringSubmatch(string(src), -1) {
				found[m[1]+m[2]] = true
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	want := []string{
		"WS-Init",
		"X-Codex-Hub-",
		"X-Codex-Hub-Email",
		"X-Codex-Hub-Plan-Type",
		"X-Codex-Hub-Rate-Limit-Shield",
		"X-Codex-Hub-Remote-Account-Id",
		"X-Codex-Hub-Subscription-Active-Until",
		"X-Codex-Hub-Subscription-Cleared",
		"X-Codex-Hub-Token-Expires-At",
	}
	if got := slices.Sorted(maps.Keys(found)); !slices.Equal(got, want) {
		t.Errorf("header names in the sources = %v, want %v", got, want)
	}
}

const (
	goldenSigV1        = "040554e5d402bb84ed5b2032d7da399bde603c8b560ea710165a5a68d189008c"
	goldenSigV1Probe   = "7e7fe2bfd792b884636f204f7040289a28164f2b35e9763df4be3a8eee52a047"
	goldenSigV2        = "3f89b14418600e8b1a75aed2a9d13385fbc2eca633be623bbfc373ef1f139182"
	goldenSigV2Probe   = "9e7ca25565ef5218b14b4e9ca1dc708e9b87edddae607391fce4b6b73422feca"
	goldenSigAdminKey  = "cxh_adm_golden"
	goldenSigAccessKey = "cxh_ak_golden"
)

type goldenAdminKeys []string

func (k goldenAdminKeys) ListActiveAdminKeyHashes(context.Context) ([]string, error) { return k, nil }

func TestGoldenGatewaySignatures(t *testing.T) {
	id := identity.CodexIdentity
	for want, got := range map[string]string{
		goldenSigV1:      hubhttp.ComputeGatewaySigV1("codex-hub-gw-v1", goldenSigAdminKey, goldenSigAccessKey, false),
		goldenSigV1Probe: hubhttp.ComputeGatewaySigV1("codex-hub-gw-v1", goldenSigAdminKey, goldenSigAccessKey, true),
		goldenSigV2:      hubhttp.ComputeGatewaySigV2("codex-hub-gw-v2", goldenSigAdminKey, goldenSigAccessKey, false, 7001, 8002),
		goldenSigV2Probe: hubhttp.ComputeGatewaySigV2("codex-hub-gw-v2", goldenSigAdminKey, goldenSigAccessKey, true, 7001, 8002),
	} {
		if got != want {
			t.Errorf("signature = %s, want %s", got, want)
		}
	}

	verifier := hubhttp.NewGatewaySigVerifier(id, goldenAdminKeys{sha256Hex("cxh_adm_other"), sha256Hex(goldenSigAdminKey)})
	p := &authz.Principal{Kind: authz.PrincipalAccountKey, AccountID: 7, APIKeyID: 42, RawToken: goldenSigAccessKey}
	signed := hubhttp.CallerClaims{UserID: 7001, APIKeyID: 8002, SessionFingerprint: "fp-1"}
	downgraded := hubhttp.CallerClaims{APIKeyID: 42, SessionFingerprint: "fp-1"}
	for _, tc := range []struct {
		name, header, sig string
		user, key         string
		want              hubhttp.CallerClaims
	}{
		{"v1 of a 0.9.7 plugin", "X-Codex-Hub-Gateway-Sig", goldenSigV1, "7001", "8002", signed},
		{"v2", "X-Codex-Hub-Gateway-Sig-V2", goldenSigV2, "7001", "8002", signed},
		{"v2 with another user", "X-Codex-Hub-Gateway-Sig-V2", goldenSigV2, "7009", "8002", downgraded},
		{"v2 with another API key", "X-Codex-Hub-Gateway-Sig-V2", goldenSigV2, "7001", "8009", downgraded},
		{"v1 in the v2 header", "X-Codex-Hub-Gateway-Sig-V2", goldenSigV1, "7001", "8002", downgraded},
		{"no signature", "X-Codex-Hub-Request-Id", "r", "7001", "8002", downgraded},
	} {
		h := http.Header{}
		h.Set(tc.header, tc.sig)
		h.Set("X-Codex-Hub-User-Id", tc.user)
		h.Set("X-Codex-Hub-Api-Key-Id", tc.key)
		h.Set("X-Codex-Hub-Session-FP", "fp-1")
		if got := verifier.Enforce(t.Context(), h, p, hubhttp.ParseCallerClaims(id, h)); got != tc.want {
			t.Errorf("%s: claims = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// 6. Environment.

func goldenConfig(t *testing.T, env map[string]string) *config.Config {
	t.Helper()
	all := map[string]string{
		"DATABASE_URL":         "postgres://localhost/db",
		"REDIS_URL":            "redis://localhost:6379",
		"CODEX_HUB_MASTER_KEY": "golden synthetic passphrase",
	}
	maps.Copy(all, env)
	cfg, err := config.FromLookup(func(name string) string { return all[name] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestGoldenEnvironment(t *testing.T) {
	want := []string{
		"CODEX_HUB_ADMIN_PASSWORD", "CODEX_HUB_ADMIN_USERNAME", "CODEX_HUB_ALLOW_PRIVATE", "CODEX_HUB_ALLOW_PRIVATE_PROXY",
		"CODEX_HUB_AUTH_BASE_URL", "CODEX_HUB_BOOTSTRAP_ADMIN_API_KEY", "CODEX_HUB_CHATGPT_BASE_URL", "CODEX_HUB_CLI_BIN",
		"CODEX_HUB_IGNORE_SINGLETON_LEASE", "CODEX_HUB_LISTEN", "CODEX_HUB_LOG_LEVEL", "CODEX_HUB_MASTER_KEY",
		"CODEX_HUB_MAX_BODY_MB", "CODEX_HUB_MAX_INFLIGHT_BODY_MB", "CODEX_HUB_PG_MAX_CONNS", "CODEX_HUB_REDIS_DB", "CODEX_HUB_REDIS_PREFIX", "CODEX_HUB_SCHEMA",
		"CODEX_HUB_STATE_DIR", "CODEX_HUB_TRUSTED_PROXIES", "DATABASE_URL", "REDIS_URL",
	}
	required := map[string]string{"DATABASE_URL": "postgres://localhost/db", "REDIS_URL": "redis://localhost", "CODEX_HUB_MASTER_KEY": "k"}
	read := map[string]bool{}
	cfg, err := config.FromLookup(func(name string) string {
		read[name] = true
		return required[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := slices.Sorted(maps.Keys(read)); !slices.Equal(got, want) {
		t.Errorf("variables read = %v\nwant %v", got, want)
	}
	if cfg.ListenAddr != ":18900" || cfg.DBSchema != "codex_hub" || cfg.RedisDB != 1 || cfg.RedisPrefix != "cxhub:" ||
		cfg.PGMaxConns != 15 || cfg.MaxBodyMB != 320 || cfg.AdminUsername != "admin" || cfg.LogLevel != "info" {
		t.Errorf("defaults = %+v", cfg.Config)
	}

	home := t.TempDir()
	t.Setenv("XDG_STATE_HOME", home)
	if dir, err := clibin.Spec().ResolveStateDir(""); err != nil || dir != filepath.Join(home, "codex-hub") {
		t.Errorf("default state directory = %q, %v", dir, err)
	}
	if spec := clibin.Spec(); spec.StateDirEnv != "CODEX_HUB_STATE_DIR" {
		t.Errorf("state directory variable = %q", spec.StateDirEnv)
	}
}

// 7. Global settings and the running service.

type goldenHub struct {
	url string
	st  *store.Store
	eng *engine.Engine
}

func startGoldenHub(t *testing.T, g goldenData, upstream http.Handler) goldenHub {
	t.Helper()
	ctx := t.Context()
	st := openGoldenStore(t, g.Deployment.MasterKey)
	mr := miniredis.RunT(t)
	vk, err := valkey.OpenFromConfig(goldenConfig(t, map[string]string{"REDIS_URL": "redis://" + mr.Addr()}).Config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = vk.Close() })
	insertDeployment(t, st.DB(), g)
	// No proxy to reach, and a token that is not about to expire.
	err = st.DB().Table("gpt_accounts").Where("id = 1").
		Updates(map[string]any{"proxy_enc": nil, "token_expires_at": time.Now().Add(24 * time.Hour)}).Error
	if err != nil {
		t.Fatal(err)
	}
	if err := st.EnsureDefaultCasbinPolicies(ctx); err != nil {
		t.Fatal(err)
	}
	enf, err := authz.NewEnforcer(ctx, st)
	if err != nil {
		t.Fatal(err)
	}
	up := httptest.NewServer(upstream)
	t.Cleanup(up.Close)
	accounts, kv := httpapi.NewStoreAccountBackend(st), httpapi.NewValkeyEngineAdapter(vk)
	eng, err := engine.New(engine.Config{
		Endpoints:            engine.Endpoints{Auth: up.URL, ChatGPT: up.URL},
		Bridge:               bridgetest.NewClient(t),
		Accounts:             accounts,
		Persistence:          kv,
		OAuthSessions:        kv,
		SessionSealer:        st.OAuthSessions(),
		Locker:               kv,
		DisableProactiveLoop: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(ctx); err != nil {
		t.Fatal(err)
	}
	api, err := httpapi.NewServer(ctx, httpapi.Config{Store: st, Valkey: vk, Enforcer: enf, Engine: eng, AccountBackend: accounts})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(api.Handler())
	t.Cleanup(func() {
		srv.Close()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = api.Shutdown(shutdown)
		_ = eng.Shutdown(shutdown)
	})
	return goldenHub{url: srv.URL, st: st, eng: eng}
}

func (h goldenHub) call(t *testing.T, method, path, key, body string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, h.url+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	for name := range resp.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-subhub-") {
			t.Errorf("%s %s answered with %s: deployed plugins only know plain HTTP", method, path, name)
		}
	}
	return resp.StatusCode, resp.Header, string(raw)
}

func TestGoldenSettingsAnswersByteForByte(t *testing.T) {
	g := loadGolden(t)
	hub := startGoldenHub(t, g, http.NotFoundHandler())
	ctx, admin := t.Context(), g.Deployment.AdminKey
	for _, tc := range g.Settings {
		// Deployed plugins skip new keys in an answer, and unconfigured built-in identity defaults moved to Linux · CLI.
		const (
			oldDesktopOrig = "Codex Desktop"
			oldDesktopUA   = "Codex Desktop/0.180.0 (Mac OS 15.7.1; arm64) unknown (Codex Desktop; 26.1215.22330)"
			newLinuxOrig   = "codex-tui"
			newLinuxUA     = "codex-tui/0.180.0 (Ubuntu 24.4.0; x86_64) xterm-256color (codex-tui; 0.180.0)"
		)
		want := strings.Replace(tc.Answer, `,"session_pool_size":`, `,"require_proxy":false,"session_pool_size":`, 1)
		if !strings.Contains(tc.Submitted, oldDesktopOrig) {
			want = strings.ReplaceAll(want, `"default_originator":"`+oldDesktopOrig+`"`, `"default_originator":"`+newLinuxOrig+`"`)
			want = strings.ReplaceAll(want, `"originator":"`+oldDesktopOrig+`"`, `"originator":"`+newLinuxOrig+`"`)
		}
		if !strings.Contains(tc.Submitted, oldDesktopUA) {
			want = strings.ReplaceAll(want, `"default_user_agent":"`+oldDesktopUA+`"`, `"default_user_agent":"`+newLinuxUA+`"`)
			want = strings.ReplaceAll(want, `"user_agent":"`+oldDesktopUA+`"`, `"user_agent":"`+newLinuxUA+`"`)
		}
		// As a row of the deployed database, read at startup.
		if err := hub.st.SaveHubSettings(ctx, []byte(tc.Submitted)); err != nil {
			t.Fatal(err)
		}
		if err := httpapi.SyncSettingsFromStore(ctx, hub.st, hub.eng); err != nil {
			t.Fatal(err)
		}
		if status, _, body := hub.call(t, http.MethodGet, "/api/v1/settings", admin, ""); status != http.StatusOK || body != want {
			t.Errorf("stored %s\n GET = %d %s\nwant %s", tc.Submitted, status, body, want)
		}
		// As a submission of the plugin or the console.
		if status, _, body := hub.call(t, http.MethodPut, "/api/v1/settings", admin, tc.Submitted); status != http.StatusOK || body != want {
			t.Errorf("PUT %s = %d %s\nwant %s", tc.Submitted, status, body, want)
		}
		if stored, err := hub.st.GetHubSettings(ctx); err != nil || string(stored) != tc.Stored {
			t.Errorf("PUT %s stored %s, %v\nwant %s", tc.Submitted, stored, err, tc.Stored)
		}
	}
	before, err := hub.st.GetHubSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range g.InvalidSettings {
		if status, _, body := hub.call(t, http.MethodPut, "/api/v1/settings", admin, tc.Submitted); status != http.StatusBadRequest || body != tc.Answer {
			t.Errorf("PUT %s = %d %s\nwant 400 %s", tc.Submitted, status, body, tc.Answer)
		}
	}
	if after, err := hub.st.GetHubSettings(ctx); err != nil || string(after) != string(before) {
		t.Errorf("a refused submission changed the stored settings to %s, %v", after, err)
	}
}

// The 14 settings, each with a value other than its default in the last case.
func TestGoldenSettingsCoverEveryField(t *testing.T) {
	g := loadGolden(t)
	var stored map[string]any
	if err := json.Unmarshal([]byte(g.Settings[len(g.Settings)-1].Stored), &stored); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"auto_credits_enabled", "auto_reset_days", "auto_reset_enabled", "auto_reset_threshold_dir", "encrypted_rectify_enabled",
		"native_websocket", "originator", "session_pool_size", "session_ttl_minutes", "telemetry_enabled", "turn_pool_size",
		"turn_ttl_minutes", "user_agent", "ws_max_connections",
	}
	if got := slices.Sorted(maps.Keys(stored)); !slices.Equal(got, want) {
		t.Fatalf("settings = %v, want %v", got, want)
	}
}

// goldenUpstream answers every call with the next status and records WebSocket handshakes.
type goldenUpstream struct {
	mu         sync.Mutex
	status     int
	handshakes []http.Header
}

func (u *goldenUpstream) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") == "" {
		u.mu.Lock()
		status := u.status
		u.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":"upstream_code","type":"upstream_type","message":"upstream text"}}`))
		return
	}
	u.mu.Lock()
	u.handshakes = append(u.handshakes, r.Header.Clone())
	u.mu.Unlock()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer conn.CloseNow()
	for {
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		if err := conn.Write(r.Context(), websocket.MessageText, []byte(`{"type":"response.completed","response":{"id":"resp_1","status":"completed"}}`)); err != nil {
			return
		}
	}
}

func TestGoldenDataPlaneErrorsArePlainHTTP(t *testing.T) {
	g := loadGolden(t)
	up := &goldenUpstream{status: http.StatusTooManyRequests}
	hub := startGoldenHub(t, g, up)
	const turn = `{"model":"gpt-6.2-sol","input":"hi","stream":true}`

	for name, tc := range map[string]struct {
		key, body string
		status    int
	}{
		"unknown key": {"cxh_ak_unknown", turn, http.StatusUnauthorized},
		"bad request": {g.Deployment.AccountKey, `{"model":"gpt-6.2-sol","input":"hi","stream":false}`, http.StatusBadRequest},
	} {
		status, _, body := hub.call(t, http.MethodPost, "/v1/responses", tc.key, tc.body)
		var env struct {
			Error map[string]any `json:"error"`
		}
		if err := json.Unmarshal([]byte(body), &env); err != nil || status != tc.status {
			t.Errorf("%s = %d %s, %v; want %d", name, status, body, err, tc.status)
			continue
		}
		for _, field := range []string{"code", "type", "message"} {
			if s, _ := env.Error[field].(string); s == "" {
				t.Errorf("%s: error.%s is missing in %s", name, field, body)
			}
		}
	}

	status, header, body := hub.call(t, http.MethodPost, "/v1/responses", g.Deployment.AccountKey, turn)
	if status != http.StatusTooManyRequests || header.Get("Retry-After") != "7" || !strings.Contains(body, `"code":"upstream_code"`) {
		t.Errorf("upstream 429 = %d, Retry-After %q, %s", status, header.Get("Retry-After"), body)
	}
}

// Plugins send up to 2500 bytes of JSON in X-Codex-Hub-WS-Init (maxWSSeedJSONBytes); the header is for the Hub alone.
func TestGoldenWSInitHeader(t *testing.T) {
	g := loadGolden(t)
	up := &goldenUpstream{status: http.StatusOK}
	hub := startGoldenHub(t, g, up)

	seed := `{"model":"gpt-6.2-sol","has_turn_input":true,"first_user_sample":""}`
	seed = strings.Replace(seed, `"first_user_sample":""`, `"first_user_sample":"`+strings.Repeat("a", 2500-len(seed))+`"`, 1)
	if len(seed) != 2500 {
		t.Fatalf("seed is %d bytes", len(seed))
	}
	conn, resp, err := websocket.Dial(t.Context(), hub.url+"/v1/responses", &websocket.DialOptions{HTTPHeader: http.Header{
		"Authorization":               {"Bearer " + g.Deployment.AccountKey},
		"X-Codex-Hub-WS-Init":         {base64.RawURLEncoding.EncodeToString([]byte(seed))},
		"X-Codex-Hub-User-Id":         {"7001"},
		"X-Codex-Hub-Client-Protocol": {"responses"},
	}})
	if err != nil {
		t.Fatalf("dial with a 2500 byte seed: %v (%+v)", err, resp)
	}
	defer conn.CloseNow()
	if err := conn.Write(t.Context(), websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-6.2-sol","input":"hi"}`)); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(t.Context()); err != nil || !strings.Contains(string(data), "response.completed") {
		t.Fatalf("first event = %s, %v", data, err)
	}

	up.mu.Lock()
	defer up.mu.Unlock()
	if len(up.handshakes) != 1 {
		t.Fatalf("%d upstream handshakes, want the one the seed opens", len(up.handshakes))
	}
	for name := range up.handshakes[0] {
		if strings.HasPrefix(strings.ToLower(name), "x-codex-hub-") {
			t.Errorf("%s reached the upstream", name)
		}
	}
}
