package codex

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest"
	"github.com/Sub2API-Devs/sup2api/next/sdk/manifest/check"
	"github.com/Sub2API-Devs/sup2api/next/sdk/pluginsdk/pluginsdktest"
)

func TestManifest080CoreValidationAndPermissions(t *testing.T) {
	dec := json.NewDecoder(bytes.NewReader(testManifest))
	dec.DisallowUnknownFields()
	var m manifest.Manifest
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode manifest.json: %v", err)
	}

	fields, _ := check.Fields(check.Validate(&m, collectPluginPackageFiles(t), check.ValidateOptions{Tooling: true}))
	for _, f := range fields {
		t.Errorf("check.Validate %s: %s (%s)", f.Field, f.Message, f.Code)
	}

	if m.Version != "0.8.11" || Version != "0.8.11" {
		t.Fatalf("manifest version = %q, plugin Version = %q, want 0.8.11", m.Version, Version)
	}
	if !strings.Contains(m.Description["en"], "0.179.0") || strings.Contains(m.Description["en"], "0.177.3") ||
		!strings.Contains(m.Description["zh"], "0.179.0") || strings.Contains(m.Description["zh"], "0.177.3") {
		t.Fatalf("manifest descriptions must reference 0.179.0: %v", m.Description)
	}

	wantCaps := []string{
		manifest.CapPlatformAdapter,
		manifest.CapPlatformWebSocket,
		manifest.CapHTTPRoutes,
		manifest.CapAppBroadcast,
		manifest.CapAppEvents,
	}
	var gotCaps []string
	for _, c := range m.Capabilities {
		gotCaps = append(gotCaps, c.ID)
	}
	if !slices.Equal(gotCaps, wantCaps) {
		t.Fatalf("capabilities = %v, want %v", gotCaps, wantCaps)
	}

	wantServices := []string{"auth.openai.com", "chatgpt.com", "ab.chatgpt.com"}
	if !slices.Equal(m.ExternalServices, wantServices) {
		t.Fatalf("externalServices = %v, want %v", m.ExternalServices, wantServices)
	}

	perms := make(map[string]manifest.HostPermission, len(m.HostPermissions))
	for _, hp := range m.HostPermissions {
		if hp.Reason["en"] == "" || hp.Reason["zh"] == "" {
			t.Errorf("hostPermission %s missing localized reason: %+v", hp.ID, hp.Reason)
		}
		perms[hp.ID] = hp
	}
	for _, reqPerm := range []string{
		"platform.register", "accounts.auto_state", "kv", "lock",
		"broadcast", "events", "routes.admin", "ui.native", "exec", "net.direct",
	} {
		if _, ok := perms[reqPerm]; !ok {
			t.Errorf("missing hostPermission %q", reqPerm)
		}
	}
	if len(perms) != 10 {
		t.Fatalf("hostPermissions count = %d, want 10: %v", len(perms), perms)
	}
	for _, lang := range []string{"en", "zh"} {
		reason := perms["net.direct"].Reason[lang]
		if !strings.Contains(reason, "HTTP/1.1") || strings.Contains(reason, "HTTP/2") || strings.Contains(reason, "HTTP2") {
			t.Errorf("net.direct reason[%s] = %q, want HTTP/1.1 (not HTTP/2)", lang, reason)
		}
	}

	t.Setenv("SUB2API_PLUGIN_BIN_DIR", "")
	t.Setenv("SUB2API_CODEX_CLI", "")
	p, err := New(testManifest)
	if err != nil {
		t.Fatal(err)
	}
	h := pluginsdktest.Start(t, p, pluginsdktest.Options{Manifest: testManifest})
	for _, c := range wantCaps {
		if !slices.Contains(h.Info.GetCapabilities(), c) {
			t.Errorf("registered runtime capability %s missing from %v", c, h.Info.GetCapabilities())
		}
	}
}

func collectPluginPackageFiles(t *testing.T) map[string][]byte {
	t.Helper()
	rootDir := filepath.Clean("../..")
	files := map[string][]byte{}
	err := filepath.WalkDir(rootDir, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case p == rootDir:
			return nil
		case strings.HasPrefix(d.Name(), ".") || d.Name() == "node_modules":
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		case d.IsDir() || !d.Type().IsRegular() || strings.HasSuffix(p, ".go"):
			return nil
		}
		rel, err := filepath.Rel(rootDir, p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = b
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}
