package auth

import (
	"testing"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("s3cr3t-passphrase!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if !VerifyPassword("s3cr3t-passphrase!", hash) {
		t.Fatal("expected correct password to verify")
	}
	if VerifyPassword("wrong-password", hash) {
		t.Fatal("expected wrong password to fail")
	}
}

func TestManagerSignedPayloadAndOIDCAllowlist(t *testing.T) {
	mgr, err := NewManager(Config{
		AdminUsername: "admin",
		AdminPassword: "test-password",
		StateSecret:   "fixed-secret",
	}, nil)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if !mgr.VerifyAdminCredentials("admin", "test-password") {
		t.Fatal("expected admin credentials to verify")
	}
	if mgr.VerifyAdminCredentials("admin", "bad") {
		t.Fatal("expected invalid password to fail")
	}

	signed := mgr.signPayload([]byte(`{"s":"abc"}`))
	got, err := mgr.verifyPayload(signed)
	if err != nil || string(got) != `{"s":"abc"}` {
		t.Fatalf("verifyPayload failed: %v %q", err, got)
	}
	if _, err := mgr.verifyPayload(signed + "tamper"); err == nil {
		t.Fatal("expected tampered payload to fail")
	}

	p := &OIDCProvider{
		cfg: OIDCConfig{
			AllowedEmails: []string{"Alice@Example.com"},
			AllowedSubs:   []string{"sub-123"},
		},
	}
	yes := true
	no := false
	if !p.isAuthorized("other", "alice@example.com", &yes) {
		t.Fatal("expected verified allowed email to pass")
	}
	if p.isAuthorized("other", "alice@example.com", &no) {
		t.Fatal("expected unverified email to be rejected")
	}
	if !p.isAuthorized("sub-123", "", nil) {
		t.Fatal("expected allowed sub to pass")
	}
	if p.isAuthorized("sub-999", "bob@example.com", &yes) {
		t.Fatal("expected non-allowlisted user to fail")
	}
}
