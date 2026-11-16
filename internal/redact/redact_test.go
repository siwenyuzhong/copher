package redact

import (
	"strings"
	"testing"
)

func mustMask(t *testing.T, in string) string {
	t.Helper()
	m, invalid := New(Config{Enabled: true})
	if len(invalid) != 0 {
		t.Fatalf("unexpected invalid patterns: %v", invalid)
	}
	out, n := m.Text(in)
	if n == 0 {
		t.Fatalf("%q was not masked at all", in)
	}
	return out
}

func TestCredentialFamilies(t *testing.T) {
	cases := map[string]string{
		"openai":             "key=sk-p" + "roj-abcdefghijklmnopqrstuvwxyz0123456789",
		"anthropic":          "sk-ant-a" + "pi03-abcdefghijklmnopqrstuvwxyz",
		"github":             "ghp_ABCD" + "EFGHIJKLMNOPQRSTUVWXYZ0123456789abcd",
		"gitlab":             "glpat-AB" + "CDEFGHIJKLMNOP1234",
		"slack":              "xoxb-" + strings.Repeat("FAKEFAKE", 4),
		"google":             "AIzaSyAB" + "CDEFGHIJKLMNOPQRSTUVWXYZ123456789",
		"stripe":             "sk_live_" + "ABCDEFGHIJKLMNOPQRSTUVWXYZ1234",
		"npm":                "npm_ABCD" + "EFGHIJKLMNOPQRSTUVWXYZ1234567890",
		"huggingface":        "hf_ABCDE" + "FGHIJKLMNOPQRSTUVWXYZ1234",
		"jwt":                "eyJhbGci" + "OiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmnopqrstuvwxyz_ABCDEFGHIJK",
		"private key":        "-----BEG" + "IN RSA PRIVATE KEY-----\nMIIEowIBAAKCAQEA\n-----END RSA PRIVATE KEY-----",
		"basic auth url":     "postgres" + "://admin:s3cr3t-value@db.internal:5432/app",
		"bearer":             "Authoriz" + "ation: Bearer abcdefghijklmnop0123456789",
		"assigned password":  "password" + ": \"correct horse battery staple\"",
		"assigned api key":   "{\"apiKey" + "\": \"abcdefghijkl123456\"}",
		"aws secret in yaml": "aws_secr" + "et_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY",
	}
	for name, in := range cases {
		out := mustMask(t, in)
		if strings.Contains(out, "MIIEowIBAAKCAQEA") || strings.Contains(out, "s3cr3t-value") ||
			strings.Contains(out, "wJalrXUtnFEMI") || strings.Contains(out, "abcdefghijkl123456") ||
			strings.Contains(out, "battery staple") {
			t.Errorf("%s: secret survived:\n%s", name, out)
		}
		if !strings.Contains(out, "[redacted") {
			t.Errorf("%s: no marker:\n%s", name, out)
		}
	}
}

// An access key id is how a leaked pair is found and rotated, so it stays readable
// while the secret beside it goes. Masking both would hide the credential and its
// address book entry at once.
func TestAwsKeyPairKeepsTheIdentifier(t *testing.T) {
	out := mustMask(t, "aws_access_key_id = AKIAIOSFODNN7EXAMPLE\naws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY")
	if !strings.Contains(out, "AKIAIOSFODNN7EXAMPLE") {
		t.Errorf("the identifier should survive:\n%s", out)
	}
	if strings.Contains(out, "wJalrXUtnFEMI") {
		t.Errorf("the secret survived:\n%s", out)
	}
}

// A mask that is invisible is worse than no mask: the reader cannot tell a value that
// was never there from one that was removed, and the model cannot say which.
func TestMaskingKeepsTheSurroundingSyntax(t *testing.T) {
	out := mustMask(t, `AWS_SECRET_ACCESS_KEY = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY`)
	if !strings.Contains(out, "AWS_SECRET_ACCESS_KEY") {
		t.Errorf("the field name disappeared, so the line no longer says what was hidden:\n%s", out)
	}
	if strings.Contains(out, "wJalrXUtnFEMI") {
		t.Errorf("the secret survived:\n%s", out)
	}

	out = mustMask(t, `Authorization: Bearer eyJhbGciOi.eyJzdWIiOi.abcdefghijklmnopqrstuvwxyz`)
	if !strings.Contains(out, "Authorization:") {
		t.Errorf("header name lost:\n%s", out)
	}
}

// The names in source code are not secrets, and a mask that rewrites them blinds the
// model on the file it was asked to read — the most common way this feature could cost
// more than it saves.
func TestSourceThatMentionsSecretsIsNotRewritten(t *testing.T) {
	m, _ := New(Config{Enabled: true})
	code := []string{
		`password := os.Getenv("APP_PASSWORD")`,
		`apiKey, err := loadAPIKey(ctx)`,
		`func (c *Client) Token() string { return c.token }`,
		`if err := validateSecret(cfg); err != nil {`,
		"// rotate the token before the release",
		`t.Run("password is required", func(t *testing.T) {})`,
	}
	for _, s := range code {
		if out, n := m.Text(s); n != 0 {
			t.Errorf("masked %d span(s) in %q -> %q", n, s, out)
		}
	}
}

func TestOrdinaryTextIsLeftAlone(t *testing.T) {
	// The shapes a coding agent actually emits. A mask that fires on these makes the
	// model blind on purpose.
	plain := []string{
		"func main() { fmt.Println(\"hello\") }",
		"src/main.go:12: undefined: foo",
		"go test ./...: ok 3.412s",
		"SELECT * FROM users WHERE id = 42",
		"the token count is 12 and the budget is 8192",
		"aws_access_key_id = AKIAIOSFODNN7EXAMPLE",
		"curl -s https://api.example.com/v1/models",
		"--- a/config.go\n+++ b/config.go",
		"PASS: TestMaskingKeepsTheSurroundingSyntax",
	}
	m, _ := New(Config{Enabled: true})
	for _, s := range plain {
		out, n := m.Text(s)
		if n != 0 {
			t.Errorf("masked %d span(s) in %q -> %q", n, s, out)
		}
	}
}

func TestConfiguredPatternsAreAdded(t *testing.T) {
	m, invalid := New(Config{Enabled: true, Patterns: []string{`internal-\d{6}`, `(?i)employee\s+(?P<v>[A-Z]{3}\d{4})`}})
	if len(invalid) != 0 {
		t.Fatalf("invalid = %v", invalid)
	}
	out, _ := m.Text(`ref internal-123456 and employee ABC1234 and sk-proj-abcdefghijklmnopqrstuvwxyz0123`)
	if strings.Contains(out, "internal-123456") || strings.Contains(out, "ABC1234") {
		t.Errorf("configured patterns did not mask:\n%s", out)
	}
	if !strings.Contains(out, "employee") {
		t.Errorf("the words around a capture group should survive:\n%s", out)
	}
	if !strings.Contains(out, "[redacted openai key]") {
		t.Errorf("built-ins must keep working alongside configured patterns:\n%s", out)
	}

	_, invalid = New(Config{Enabled: true, Patterns: []string{"([unclosed"}})
	if len(invalid) != 1 {
		t.Errorf("an expression that does not compile must be reported, got %v", invalid)
	}
}

func TestDisabledConfigurationMasksNothing(t *testing.T) {
	m, _ := New(Config{Enabled: false, Patterns: []string{"sk-.*"}})
	if m != nil {
		t.Fatal("off means off")
	}
	var nilMask *Masker
	out, n := nilMask.Text("sk-proj-abcdefghijklmnopqrstuvwxyz")
	if n != 0 || out != "sk-proj-abcdefghijklmnopqrstuvwxyz" {
		t.Errorf("a nil masker must be inert, got %q (%d)", out, n)
	}
}

func TestCountReportsHowMuchWasRemoved(t *testing.T) {
	m, _ := New(Config{Enabled: true})
	out, n := m.Text("ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789abcd and sk-proj-abcdefghijklmnopqrstuvwxyz0123456789")
	if n != 2 {
		t.Errorf("n = %d, want 2:\n%s", n, out)
	}
	if strings.Count(out, "[redacted") != 2 {
		t.Errorf("markers = %d:\n%s", strings.Count(out, "[redacted"), out)
	}
}
