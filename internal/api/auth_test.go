package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSignAndParseTokenRoundTrip(t *testing.T) {
	secret := []byte("unit-test-secret")
	claims := Claims{UID: 7, Username: "operator", Role: "operator", DisplayName: "运维人员", Exp: time.Now().Add(time.Hour).Unix()}
	token := signToken(secret, claims)
	got, err := parseToken(secret, token)
	if err != nil {
		t.Fatalf("parseToken failed: %v", err)
	}
	if *got != claims {
		t.Fatalf("claims mismatch: got %+v want %+v", *got, claims)
	}
}

func TestParseTokenRejectsInvalidInputs(t *testing.T) {
	secret := []byte("unit-test-secret")
	valid := signToken(secret, Claims{UID: 1, Username: "viewer", Role: "viewer", Exp: time.Now().Add(time.Hour).Unix()})

	if _, err := parseToken([]byte("other-secret"), valid); err == nil {
		t.Fatal("wrong secret must fail")
	}
	parts := strings.Split(valid, ".")
	if _, err := parseToken(secret, parts[0]+"."+strings.Repeat("A", len(parts[1]))); err == nil {
		t.Fatal("tampered signature must fail")
	}
	if _, err := parseToken(secret, "onlyone"); err == nil {
		t.Fatal("malformed token must fail")
	}
	if _, err := parseToken(secret, "a.b.c"); err == nil {
		t.Fatal("token with extra parts must fail")
	}

	expired := signToken(secret, Claims{UID: 1, Role: "viewer", Exp: time.Now().Add(-time.Minute).Unix()})
	if _, err := parseToken(secret, expired); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Fatalf("expired token must fail with expired, got %v", err)
	}

	badPayload := base64.RawURLEncoding.EncodeToString([]byte("not-json"))
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(badPayload))
	badJSON := badPayload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if _, err := parseToken(secret, badJSON); err == nil {
		t.Fatal("invalid payload must fail")
	}

	badB64 := "!!!not-base64!!!"
	mac2 := hmac.New(sha256.New, secret)
	mac2.Write([]byte(badB64))
	badBase64Token := badB64 + "." + base64.RawURLEncoding.EncodeToString(mac2.Sum(nil))
	if _, err := parseToken(secret, badBase64Token); err == nil {
		t.Fatal("invalid base64 payload must fail")
	}
}

func TestRoleLevelOrdering(t *testing.T) {
	if roleLevel("admin") != 3 || roleLevel("operator") != 2 || roleLevel("viewer") != 1 || roleLevel("guest") != 0 {
		t.Fatal("unexpected role level mapping")
	}
	if roleLevel("admin") <= roleLevel("operator") || roleLevel("operator") <= roleLevel("viewer") || roleLevel("viewer") <= roleLevel("guest") {
		t.Fatal("role levels must be strictly ordered")
	}
}

func TestClaimsContextHelpers(t *testing.T) {
	if claimsFrom(httptest.NewRequest("GET", "/", nil)) != nil {
		t.Fatal("missing claims should return nil")
	}
	claims := &Claims{UID: 3, Username: "admin", Role: "admin"}
	r := setClaims(httptest.NewRequest("GET", "/", nil), claims)
	if got := claimsFrom(r); got == nil || got.UID != 3 || got.Username != "admin" {
		t.Fatalf("claims not round-tripped: %+v", got)
	}
}
