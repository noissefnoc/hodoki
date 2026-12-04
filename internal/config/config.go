package config

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/noissefnoc/hodoki/internal/model"
)

const DefaultConfigFileName = ".hodoki.toml"

// Config represents the merged configuration for a hodoki run.
type Config struct {
	Scan ScanConfig `toml:"scan"`
	Slop SlopConfig `toml:"slop"`
}

// ScanConfig controls file discovery and graph traversal bounds.
type ScanConfig struct {
	Exclude      []string `toml:"exclude"`
	MaxHops      int      `toml:"max_hops"`
	MaxScanFiles int      `toml:"max_scan_files"`
	Workers      int      `toml:"workers"`
}

// SlopConfig controls Anti-Slop thresholds, disabled rules, and overrides.
type SlopConfig struct {
	DisabledRules          []string          `toml:"disabled_rules"`
	UntestedBloatLines     int               `toml:"untested_bloat_lines"`
	AssertionlessTestLines int               `toml:"assertionless_test_lines"`
	DuplicateMinLines      int               `toml:"duplicate_min_lines"`
	CriticalPaths          []string          `toml:"critical_paths"`
	SeverityOverride       map[string]string `toml:"severity_override"`
}

// Default returns a Config populated with safe, well-tuned defaults.
func Default() Config {
	return Config{
		Scan: ScanConfig{
			Exclude: []string{
				"**/node_modules/**",
				"**/dist/**",
				"**/build/**",
				"**/.next/**",
				"**/.venv/**",
				"**/venv/**",
				"**/__pycache__/**",
				"**/vendor/**",
				"**/*.min.js",
				"**/*.min.css",
				"**/*.generated.*",
				"**/*.pb.go",
				"**/package-lock.json",
				"**/yarn.lock",
				"**/pnpm-lock.yaml",
				"**/go.sum",
			},
			MaxHops:      3,
			MaxScanFiles: 5000,
			Workers:      0,
		},
		Slop: SlopConfig{
			DisabledRules:          nil,
			UntestedBloatLines:     250,
			AssertionlessTestLines: 15,
			DuplicateMinLines:      6,
			CriticalPaths: []string{
				"auth",
				"payment",
				"billing",
				"security",
				"crypto",
				"migration",
				"migrations",
				".github/workflows",
				"Dockerfile",
				"terraform",
			},
			SeverityOverride: map[string]string{},
		},
	}
}

// Load reads .hodoki.toml from explicitPath (if non-empty) or repoRoot/.hodoki.toml.
// If no default config file exists, Default() is returned without error.
func Load(repoRoot, explicitPath string) (Config, error) {
	cfg := Default()

	target := explicitPath
	if target == "" && repoRoot != "" {
		candidate := filepath.Join(repoRoot, DefaultConfigFileName)
		if _, err := os.Stat(candidate); err == nil {
			target = candidate
		} else if !errors.Is(err, os.ErrNotExist) {
			return cfg, fmt.Errorf("stat config %s: %w", candidate, err)
		}
	}

	if target == "" {
		return cfg, nil
	}

	data, err := os.ReadFile(target)
	if err != nil {
		return cfg, fmt.Errorf("read config %s: %w", target, err)
	}

	if _, err := toml.Decode(string(data), &cfg); err != nil {
		return cfg, fmt.Errorf("parse config %s: %w", target, err)
	}

	cfg.normalize()
	return cfg, nil
}

func (c *Config) normalize() {
	if c.Scan.MaxHops <= 0 {
		c.Scan.MaxHops = 3
	}
	if c.Scan.MaxScanFiles <= 0 {
		c.Scan.MaxScanFiles = 5000
	}
	if c.Slop.UntestedBloatLines <= 0 {
		c.Slop.UntestedBloatLines = 250
	}
	if c.Slop.AssertionlessTestLines <= 0 {
		c.Slop.AssertionlessTestLines = 15
	}
	if c.Slop.DuplicateMinLines <= 1 {
		c.Slop.DuplicateMinLines = 6
	}
	if c.Slop.SeverityOverride == nil {
		c.Slop.SeverityOverride = map[string]string{}
	}
}

// EffectiveWorkers resolves Workers == 0 to runtime.NumCPU().
func (c Config) EffectiveWorkers() int {
	if c.Scan.Workers > 0 {
		return c.Scan.Workers
	}
	n := runtime.NumCPU()
	if n < 1 {
		return 1
	}
	return n
}

// IsRuleDisabled reports whether a rule ID has been disabled via config.
func (c Config) IsRuleDisabled(ruleID string) bool {
	for _, id := range c.Slop.DisabledRules {
		if strings.EqualFold(strings.TrimSpace(id), ruleID) {
			return true
		}
	}
	return false
}

// EffectiveSeverity applies any configured severity override for ruleID.
func (c Config) EffectiveSeverity(ruleID string, defaultSev model.Severity) model.Severity {
	raw, ok := c.Slop.SeverityOverride[ruleID]
	if !ok {
		return defaultSev
	}
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case string(model.SeverityCritical):
		return model.SeverityCritical
	case string(model.SeverityHigh):
		return model.SeverityHigh
	case string(model.SeverityMedium):
		return model.SeverityMedium
	case string(model.SeverityLow):
		return model.SeverityLow
	case string(model.SeverityInfo):
		return model.SeverityInfo
	default:
		return defaultSev
	}
}

// IsExcluded reports whether a repo-relative slash path matches any exclude glob.
func (c Config) IsExcluded(relPath string) bool {
	clean := path.Clean(filepath.ToSlash(relPath))
	for _, pattern := range c.Scan.Exclude {
		if matchGlob(pattern, clean) {
			return true
		}
	}
	return false
}

// IsCriticalPath reports whether a repo-relative path touches a configured critical area.
// Pure documentation files (.md, .mdx, .rst, .txt, .adoc) are excluded to avoid translation/doc noise.
func (c Config) IsCriticalPath(relPath string) bool {
	lower := strings.ToLower(filepath.ToSlash(relPath))
	switch path.Ext(lower) {
	case ".md", ".mdx", ".rst", ".txt", ".adoc":
		return false
	}
	segments := strings.Split(lower, "/")
	for _, crit := range c.Slop.CriticalPaths {
		needle := strings.ToLower(strings.TrimSpace(filepath.ToSlash(crit)))
		if needle == "" {
			continue
		}
		if strings.Contains(needle, "/") {
			if strings.Contains(lower, needle) {
				return true
			}
			continue
		}
		for _, seg := range segments {
			if seg == needle || strings.HasPrefix(seg, needle+".") || strings.HasPrefix(seg, needle+"_") || strings.HasPrefix(seg, needle+"-") {
				return true
			}
		}
	}
	return false
}

// matchGlob matches repo-relative slash paths supporting "**" wildcards.
func matchGlob(pattern, target string) bool {
	pattern = filepath.ToSlash(strings.TrimSpace(pattern))
	if pattern == "" {
		return false
	}
	if !strings.Contains(pattern, "**") {
		ok, err := path.Match(pattern, target)
		return err == nil && ok
	}
	return matchDoublestar(strings.Split(pattern, "/"), strings.Split(target, "/"))
}

func matchDoublestar(patParts, targetParts []string) bool {
	if len(patParts) == 0 {
		return len(targetParts) == 0
	}
	if patParts[0] == "**" {
		// "**" matches zero or more directory segments.
		if matchDoublestar(patParts[1:], targetParts) {
			return true
		}
		if len(targetParts) > 0 {
			return matchDoublestar(patParts, targetParts[1:])
		}
		return false
	}
	if len(targetParts) == 0 {
		return false
	}
	ok, err := path.Match(patParts[0], targetParts[0])
	if err != nil || !ok {
		return false
	}
	return matchDoublestar(patParts[1:], targetParts[1:])
}
