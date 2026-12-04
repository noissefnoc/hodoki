package slop

import (
	"regexp"
	"strings"
)

type secretPattern struct {
	name string
	re   *regexp.Regexp
	// secretGroup is the submatch index holding the sensitive value (0 = whole match).
	secretGroup int
}

var secretPatterns = []secretPattern{
	{
		name:        "Private Key",
		re:          regexp.MustCompile(`-----BEGIN (?:RSA |EC |DSA |OPENSSH |PGP )?PRIVATE KEY-----`),
		secretGroup: 0,
	},
	{
		name:        "AWS Access Key",
		re:          regexp.MustCompile(`\b(AKIA[0-9A-Z]{16})\b`),
		secretGroup: 1,
	},
	{
		name:        "GitHub Token",
		re:          regexp.MustCompile(`\b(gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{22,})\b`),
		secretGroup: 1,
	},
	{
		name:        "Slack Token",
		re:          regexp.MustCompile(`\b(xox[baprs]-[0-9A-Za-z-]{10,})\b`),
		secretGroup: 1,
	},
	{
		name:        "OpenAI/Anthropic API Key",
		re:          regexp.MustCompile(`\b(sk-(?:ant-|proj-)?[A-Za-z0-9_-]{20,})\b`),
		secretGroup: 1,
	},
	{
		name:        "Hardcoded Secret Assignment",
		re:          regexp.MustCompile(`(?i)\b(?:api[_-]?key|secret[_-]?key|access[_-]?token|auth[_-]?token|private[_-]?key|client[_-]?secret|password)\s*[:=]\s*["']([A-Za-z0-9/+=._-]{16,})["']`),
		secretGroup: 1,
	},
}

var placeholderWords = []string{
	"example", "sample", "dummy", "changeme", "placeholder", "your_", "your-",
	"xxxx", "0000", "1111", "test_key", "fake", "mock", "redacted",
}

// MaskSecret obscures a secret value so raw credentials are never emitted.
func MaskSecret(secret string) string {
	if len(secret) <= 8 {
		return "****"
	}
	return secret[:4] + "****" + secret[len(secret)-2:]
}

// detectSecret inspects a single added line and returns (kind, maskedSnippet, found).
func detectSecret(line string) (string, string, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", "", false
	}
	for _, pat := range secretPatterns {
		loc := pat.re.FindStringSubmatchIndex(trimmed)
		if loc == nil {
			continue
		}
		startIdx := loc[pat.secretGroup*2]
		endIdx := loc[pat.secretGroup*2+1]
		if startIdx < 0 || endIdx <= startIdx {
			continue
		}
		rawSecret := trimmed[startIdx:endIdx]
		if pat.name == "Hardcoded Secret Assignment" && looksLikePlaceholder(rawSecret) {
			continue
		}
		masked := trimmed[:startIdx] + MaskSecret(rawSecret) + trimmed[endIdx:]
		if len(masked) > 120 {
			masked = masked[:117] + "..."
		}
		return pat.name, masked, true
	}
	return "", "", false
}

func looksLikePlaceholder(val string) bool {
	lower := strings.ToLower(val)
	for _, w := range placeholderWords {
		if strings.Contains(lower, w) {
			return true
		}
	}
	// Very low character diversity (e.g., "aaaaaaaaaaaaaaaa").
	uniq := make(map[rune]bool)
	for _, r := range val {
		uniq[r] = true
	}
	return len(uniq) <= 3
}
