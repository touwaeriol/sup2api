package core

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// settingOf finds SQL reading one named key of a settings column.
var settingOf = regexp.MustCompile(`\bsettings\s*->>?\s*'`)

// pluginNameUses lists where src decides by a plugin's name or reads a named
// setting of an account: a comparison or a switch of a plugin key against a
// string literal, and SQL picking a literal key of a settings column.
func pluginNameUses(t *testing.T, name string, src any) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	report := func(n ast.Node) { out = append(out, fset.Position(n.Pos()).String()) }
	literal := func(e ast.Expr) bool {
		l, ok := e.(*ast.BasicLit)
		return ok && l.Kind == token.STRING && l.Value != `""`
	}
	ast.Inspect(file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.BinaryExpr:
			if (n.Op == token.EQL || n.Op == token.NEQ) && (isPluginKey(n.X) && literal(n.Y) || isPluginKey(n.Y) && literal(n.X)) {
				report(n)
			}
		case *ast.SwitchStmt:
			if n.Tag == nil || !isPluginKey(n.Tag) {
				return true
			}
			for _, c := range n.Body.List {
				if slices.ContainsFunc(c.(*ast.CaseClause).List, literal) {
					report(c)
				}
			}
		case *ast.BasicLit:
			if n.Kind == token.STRING && settingOf.MatchString(n.Value) {
				report(n)
			}
		}
		return true
	})
	return out
}

// isPluginKey reports an expression naming a plugin's key: pluginKey,
// x.PluginKey, x.Plugin.Key.
func isPluginKey(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return strings.EqualFold(e.Name, "pluginKey")
	case *ast.SelectorExpr:
		if e.Sel.Name != "Key" {
			return isPluginKey(e.Sel)
		}
		switch x := e.X.(type) {
		case *ast.Ident:
			return strings.EqualFold(x.Name, "plugin")
		case *ast.SelectorExpr:
			return x.Sel.Name == "Plugin"
		}
	}
	return false
}

// The core knows no plugin by name: what a plugin's accounts do differently
// is declared in its manifest and applied by the declaration (count_tokens:
// protocolSwitches, CONTRACTS §176).
func TestCoreDecidesByNoPluginName(t *testing.T) {
	bad := `package x
var _ = a.PluginKey == "anthropic" || "relay" != pluginKey || b.Plugin.Key == "newapi"
const q = "SELECT a.settings->'count_tokens'"
func f() { switch r.PluginKey { case "sub2api": } }`
	if got := pluginNameUses(t, "bad.go", bad); len(got) != 5 {
		t.Fatalf("the check finds %v in its fixture, want 5", got)
	}
	good := `package x
var _ = a.PluginKey == b.PluginKey || pluginKey == "" || ap.Platform == "anthropic" || event.Key == "settings.x"`
	if got := pluginNameUses(t, "good.go", good); len(got) != 0 {
		t.Fatalf("the check refuses %v of its fixture", got)
	}
	for _, root := range []string{"..", "../../cmd"} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case d.IsDir() && d.Name() == "testdata":
				return filepath.SkipDir
			case d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go"):
				return nil
			}
			for _, at := range pluginNameUses(t, path, nil) {
				t.Errorf("%s: declare it in the plugin's manifest instead of naming the plugin or its setting in the core", at)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}
