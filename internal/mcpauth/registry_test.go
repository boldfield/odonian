package mcpauth

import (
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestRedirectMatching(t *testing.T) {
	tests := []struct {
		name       string
		configured string
		requested  string
		want       bool
	}{
		{"exact", "https://a.example/cb", "https://a.example/cb", true},
		{"loopback other port", "http://127.0.0.1/cb", "http://127.0.0.1:54321/cb", true},
		{"loopback localhost port", "http://localhost:3000/cb", "http://localhost:4000/cb", true},
		{"loopback to no port", "http://localhost:3000/cb", "http://localhost/cb", true},
		{"loopback different path", "http://127.0.0.1/cb", "http://127.0.0.1:1/other", false},
		{"trailing slash", "https://a.example/cb", "https://a.example/cb/", false},
		{"loopback trailing slash", "http://127.0.0.1/cb", "http://127.0.0.1:1/cb/", false},
		{"added query", "https://a.example/cb", "https://a.example/cb?x=1", false},
		{"loopback added query", "http://127.0.0.1/cb", "http://127.0.0.1:1/cb?x=1", false},
		{"different scheme", "https://a.example/cb", "http://a.example/cb", false},
		{"loopback https request", "http://127.0.0.1/cb", "https://127.0.0.1:1/cb", false},
		{"localhost vs 127", "http://localhost/cb", "http://127.0.0.1:1/cb", false},
		{"127 vs localhost", "http://127.0.0.1/cb", "http://localhost:1/cb", false},
		{"non-loopback port", "https://a.example/cb", "https://a.example:8443/cb", false},
		{"non-loopback http port", "http://a.example/cb", "http://a.example:81/cb", false},
		{"loopback to non-loopback", "http://127.0.0.1/cb", "http://evil.example:1/cb", false},
		{"userinfo", "https://a.example/cb", "https://u:p@a.example/cb", false},
		{"loopback userinfo", "http://127.0.0.1/cb", "http://u@127.0.0.1:1/cb", false},
		{"loopback userinfo host trick", "http://127.0.0.1/cb", "http://127.0.0.1:80@evil.example/cb", false},
		{"https loopback no port exception", "https://127.0.0.1/cb", "https://127.0.0.1:1/cb", false},
		{"case folding", "https://a.example/cb", "https://A.example/cb", false},
		{"loopback case", "http://localhost/cb", "http://LOCALHOST:1/cb", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := NewRegistry([]Client{{ClientID: "c", RedirectURIs: []string{tt.configured}}})
			if got := reg.RedirectAllowed("c", tt.requested); got != tt.want {
				t.Errorf("RedirectAllowed(%q, %q) = %v, want %v", tt.configured, tt.requested, got, tt.want)
			}
		})
	}
}

func TestRegistryLookup(t *testing.T) {
	reg := NewRegistry([]Client{{ClientID: "c", Name: "C", RedirectURIs: []string{"https://a.example/cb"}}})
	if c, ok := reg.Lookup("c"); !ok || c.Name != "C" {
		t.Errorf("lookup c: %v %v", c, ok)
	}
	if _, ok := reg.Lookup("nope"); ok {
		t.Error("unknown client found")
	}
	if reg.RedirectAllowed("nope", "https://a.example/cb") {
		t.Error("unknown client allowed")
	}
}

func TestParamQuery(t *testing.T) {
	cases := []struct {
		query   string
		want    string
		wantErr bool
	}{
		{"a=1", "1", false},
		{"b=1", "", false},
		{"a=1&a=2", "", true},
		{"a=1&a=1", "", true},
		{"a=&a=", "", true},
	}
	for _, c := range cases {
		r := httptest.NewRequest("GET", "/x?"+c.query, nil)
		got, err := Param(r, "a")
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("%q: got %q, %v", c.query, got, err)
		}
		if c.wantErr && !errors.Is(err, ErrRepeatedParam) {
			t.Errorf("%q: err %v not ErrRepeatedParam", c.query, err)
		}
	}
}

func TestParamForm(t *testing.T) {
	post := func(target, body string) *http.Request {
		r := httptest.NewRequest("POST", target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return r
	}
	if got, err := Param(post("/x", url.Values{"a": {"1"}}.Encode()), "a"); got != "1" || err != nil {
		t.Errorf("single: %q %v", got, err)
	}
	if _, err := Param(post("/x", "a=1&a=2"), "a"); !errors.Is(err, ErrRepeatedParam) {
		t.Errorf("repeated in body: %v", err)
	}
	if _, err := Param(post("/x?a=1", "a=2"), "a"); !errors.Is(err, ErrRepeatedParam) {
		t.Errorf("query and body: %v", err)
	}
	if got, err := Param(post("/x", "b=2"), "a"); got != "" || err != nil {
		t.Errorf("absent: %q %v", got, err)
	}
}

func TestVerifyS256(t *testing.T) {
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if !VerifyS256(verifier, challenge) {
		t.Error("RFC 7636 appendix B example rejected")
	}
	if VerifyS256("dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXj", challenge) {
		t.Error("wrong verifier accepted")
	}
	if VerifyS256(verifier, "") {
		t.Error("empty challenge accepted")
	}
	for name, v := range map[string]string{
		"too short": strings.Repeat("a", 42),
		"too long":  strings.Repeat("a", 129),
		"space":     strings.Repeat("a", 42) + " ",
		"plus":      strings.Repeat("a", 42) + "+",
		"slash":     strings.Repeat("a", 42) + "/",
		"equals":    strings.Repeat("a", 42) + "=",
		"non-ascii": strings.Repeat("a", 42) + "é",
		"empty":     "",
	} {
		if ValidCodeVerifier(v) {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, v := range []string{strings.Repeat("a", 43), strings.Repeat("A-._~9", 21) + "ab"} {
		if !ValidCodeVerifier(v) {
			t.Errorf("%q rejected", v)
		}
	}
	// A verifier of invalid form is rejected even if its hash matches.
	short := strings.Repeat("a", 42)
	if VerifyS256(short, pkceChallenge(short)) {
		t.Error("short verifier accepted with matching challenge")
	}
}

func pkceChallenge(v string) string {
	sum := sha256.Sum256([]byte(v))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
