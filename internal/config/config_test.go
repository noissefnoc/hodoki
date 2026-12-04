package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/noissefnoc/hodoki/internal/model"
)

func TestLoadDefaultWhenMissing(t *testing.T) {
	dir := t.TempDir()
	cfg, err := Load(dir, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if cfg.Scan.MaxHops != 3 {
		t.Errorf("expected default MaxHops=3, got %d", cfg.Scan.MaxHops)
	}
	if cfg.Slop.UntestedBloatLines != 250 {
		t.Errorf("expected default UntestedBloatLines=250, got %d", cfg.Slop.UntestedBloatLines)
	}
}

func TestLoadCustomTOML(t *testing.T) {
	dir := t.TempDir()
	content := `
[scan]
exclude = ["**/custom_gen/**", "*.lock"]
max_hops = 2
max_scan_files = 1000
workers = 4

[slop]
disabled_rules = ["duplicate-slop"]
untested_bloat_lines = 400
critical_paths = ["secrets", ".github/workflows"]

[slop.severity_override]
as-any = "low"
`
	if err := os.WriteFile(filepath.Join(dir, DefaultConfigFileName), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := Load(dir, "")
	if err != nil {
		t.Fatalf("load config: %v", err)
	}

	if cfg.Scan.MaxHops != 2 || cfg.Scan.MaxScanFiles != 1000 || cfg.EffectiveWorkers() != 4 {
		t.Errorf("unexpected scan config: %+v", cfg.Scan)
	}
	if !cfg.IsRuleDisabled("duplicate-slop") {
		t.Errorf("expected duplicate-slop to be disabled")
	}
	if cfg.IsRuleDisabled("as-any") {
		t.Errorf("expected as-any to remain enabled")
	}
	if got := cfg.EffectiveSeverity("as-any", model.SeverityHigh); got != model.SeverityLow {
		t.Errorf("expected overridden severity low, got %s", got)
	}
	if !cfg.IsExcluded("src/custom_gen/foo.ts") {
		t.Errorf("expected src/custom_gen/foo.ts to be excluded")
	}
	if !cfg.IsExcluded("foo.lock") {
		t.Errorf("expected foo.lock to be excluded")
	}
	if cfg.IsExcluded("src/app.ts") {
		t.Errorf("expected src/app.ts not to be excluded")
	}
	if !cfg.IsCriticalPath(".github/workflows/test.yml") {
		t.Errorf("expected workflow file to match critical path")
	}
	if !cfg.IsCriticalPath("pkg/secrets/vault.go") {
		t.Errorf("expected secrets dir to match critical path")
	}
	if cfg.IsCriticalPath("pkg/utils/math.go") {
		t.Errorf("expected math.go not to match critical path")
	}
	// Pure documentation files under security/auth directories must not trigger critical-path noise.
	defCfg := Default()
	if defCfg.IsCriticalPath("docs/en/docs/tutorial/security/oauth2-jwt.md") {
		t.Errorf("expected markdown doc not to trigger critical-path-touch")
	}
	if !defCfg.IsCriticalPath("docs_src/security/tutorial003.py") {
		t.Errorf("expected python source under security/ to still trigger critical-path-touch")
	}
}

func TestDefaultExcludeGlobs(t *testing.T) {
	cfg := Default()
	excluded := []string{
		"node_modules/react/index.js",
		"packages/web/node_modules/foo/bar.ts",
		"dist/bundle.js",
		"web/static/app.min.js",
		"api/proto/service.pb.go",
		"go.sum",
	}
	for _, p := range excluded {
		if !cfg.IsExcluded(p) {
			t.Errorf("expected %q to be excluded", p)
		}
	}
	included := []string{
		"src/index.ts",
		"cmd/hodoki/main.go",
		"app/services/auth.py",
	}
	for _, p := range included {
		if cfg.IsExcluded(p) {
			t.Errorf("expected %q not to be excluded", p)
		}
	}
}
