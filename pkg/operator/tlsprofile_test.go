package operator

import (
	"testing"
)

func TestSplitCSVTokens(t *testing.T) {
	got := SplitCSVTokens("X25519MLKEM768, X25519, P-256")
	want := []string{"X25519MLKEM768", "X25519", "P-256"}
	if len(got) != len(want) {
		t.Fatalf("len=%d want %d (%v)", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("[%d]=%q want %q", i, got[i], want[i])
		}
	}
}

func TestMissingTokensRejectsSubstringFalsePositive(t *testing.T) {
	have := SplitCSVTokens("X25519MLKEM768,P-256,P-384")
	missing := missingTokens(have, []string{"X25519"})
	if len(missing) != 1 || missing[0] != "X25519" {
		t.Fatalf("expected X25519 missing, got %v", missing)
	}
}

func TestParseNginxDirectiveIgnoresComments(t *testing.T) {
	conf := `
# ssl_ecdh_curve X25519MLKEM768:X25519;
ssl_protocols TLSv1.2 TLSv1.3;
ssl_ecdh_curve P-384;
`
	protocols, ok := ParseNginxDirective(conf, "ssl_protocols")
	if !ok || protocols != "TLSv1.2 TLSv1.3" {
		t.Fatalf("ssl_protocols=%q ok=%v", protocols, ok)
	}
	curves, ok := ParseNginxDirective(conf, "ssl_ecdh_curve")
	if !ok || curves != "P-384" {
		t.Fatalf("ssl_ecdh_curve=%q ok=%v", curves, ok)
	}
}

func TestCustomTLSGroupsFromProfile(t *testing.T) {
	got := CustomTLSGroupsFromProfile(map[string]any{
		"type": "Custom",
		"custom": map[string]any{
			"groups": []any{"secp384r1"},
		},
	})
	if len(got) != 1 || got[0] != "secp384r1" {
		t.Fatalf("got %v", got)
	}
	if CustomTLSGroupsFromProfile(map[string]any{"type": "Custom", "custom": map[string]any{}}) != nil &&
		len(CustomTLSGroupsFromProfile(map[string]any{"type": "Custom", "custom": map[string]any{}})) != 0 {
		t.Fatal("expected empty groups when field absent")
	}
	if CustomTLSGroupsFromProfile(nil) != nil {
		t.Fatal("expected nil for nil profile")
	}
}

func TestParseNginxDirectiveInsideServerBlock(t *testing.T) {
	conf := `
http {
  server {
    ssl_protocols TLSv1.2 TLSv1.3;
    ssl_ecdh_curve X25519MLKEM768:X25519:P-256:P-384;
    listen 8443 ssl;
  }
}
`
	protocols, ok := ParseNginxDirective(conf, "ssl_protocols")
	if !ok || protocols != "TLSv1.2 TLSv1.3" {
		t.Fatalf("ssl_protocols=%q ok=%v", protocols, ok)
	}
	curves, ok := ParseNginxDirective(conf, "ssl_ecdh_curve")
	if !ok || curves != "X25519MLKEM768:X25519:P-256:P-384" {
		t.Fatalf("ssl_ecdh_curve=%q ok=%v", curves, ok)
	}
}

func TestAssertModernProtocolsExclusive(t *testing.T) {
	tokens := SplitSpaceTokens("TLSv1.2 TLSv1.3")
	missing := missingTokens(tokens, []string{"TLSv1.3"})
	if len(missing) != 0 {
		t.Fatalf("unexpected missing %v", missing)
	}
	set := tokenSet([]string{"TLSv1.3"})
	if set["TLSv1.2"] {
		t.Fatal("TLSv1.2 should not be in exclusive Modern set")
	}
	if !set["TLSv1.3"] {
		t.Fatal("TLSv1.3 should be in exclusive Modern set")
	}
}

func TestModernTLSProfileSupported(t *testing.T) {
	cases := []struct {
		version string
		want    bool
	}{
		{"4.16.3", false},
		{"4.17.0", true},
		{"4.18.1", true},
		{"5.0.0", true},
		{"", false},
		{"not-a-version", false},
	}
	for _, tc := range cases {
		if got := ModernTLSProfileSupported(tc.version); got != tc.want {
			t.Fatalf("ModernTLSProfileSupported(%q)=%v want %v", tc.version, got, tc.want)
		}
	}
}

func TestIsTLSProfileUnsupportedError(t *testing.T) {
	if IsTLSProfileUnsupportedError(nil) {
		t.Fatal("nil should not be unsupported")
	}
	err := &fakeErr{msg: `APIServer.config.openshift.io "cluster" is invalid: spec.tlsSecurityProfile.type: Unsupported value`}
	if !IsTLSProfileUnsupportedError(err) {
		t.Fatal("expected unsupported detection")
	}
	err = &fakeErr{msg: "Unauthorized"}
	if IsTLSProfileUnsupportedError(err) {
		t.Fatal("auth errors must not be treated as unsupported")
	}
}

type fakeErr struct{ msg string }

func (e *fakeErr) Error() string { return e.msg }
