package promptspec

import "regexp"

var secretPatterns = []struct {
	name    string
	pattern *regexp.Regexp
}{
	{name: "PEM private key", pattern: regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
	{name: "Forge API key", pattern: regexp.MustCompile(`ftk_[A-Za-z0-9_-]{16,}`)},
	{name: "model provider API key", pattern: regexp.MustCompile(`sk-[A-Za-z0-9_-]{20,}`)},
	{name: "AWS access key", pattern: regexp.MustCompile(`AKIA[0-9A-Z]{16}`)},
	{name: "GitHub token", pattern: regexp.MustCompile(`gh[po]_[A-Za-z0-9]{36}`)},
	{
		name: "Bearer JWT",
		pattern: regexp.MustCompile(
			`(?i:\bBearer)[ \t]+eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{16,}`,
		),
	},
	{
		name: "Authorization Bearer token",
		pattern: regexp.MustCompile(
			`(?i:\bAuthorization)["\\]*\s*:\s*["\\]*(?i:Bearer)[ \t]+[A-Za-z0-9_~+./-]{32,}=*`,
		),
	},
}

// ScanSecrets returns SecretDetected with the type of credential when text
// matches a supported pattern. The error omits the credential value.
func ScanSecrets(text string) error {
	return scanSecrets(text, "")
}

func scanSecrets(text, path string) error {
	for _, candidate := range secretPatterns {
		if candidate.pattern.MatchString(text) {
			return specError(SecretDetected, path, "detected "+candidate.name)
		}
	}
	return nil
}
