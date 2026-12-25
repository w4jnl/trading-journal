package auth

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/w4jnl/trading-journal/internal/db/dbtest"
	"github.com/w4jnl/trading-journal/internal/models"
)

func TestValidUsername(t *testing.T) {
	for _, ok := range []string{"admin", "jan.de-vries", "bob_2", "trader@example.com", "a+b@example.com", "Žofie", "two words"} {
		if err := ValidUsername(ok); err != nil {
			t.Errorf("%q refused", ok)
		}
	}
	for _, bad := range []string{"", ".", "..", "../x", "a/b", `a\b`, ".hidden", " lead", "trail ", "<img src=x>", "a\x00b", "a\nb", strings.Repeat("x", 65)} {
		if ValidUsername(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// A proxy may only provision a usable name; one it already knows is let in.
func TestProxyProvisionsOnlyValidNames(t *testing.T) {
	conn := dbtest.Open(t, "test")
	q := models.New(conn)
	a, err := NewProxyAuth(conn, q, ProxyAuthOptions{UserHeader: "Remote-User", TrustedProxies: []string{"192.0.2.0/24"}, AutoProvision: true})
	if err != nil {
		t.Fatal(err)
	}
	ask := func(name string) *User {
		t.Helper()
		r := httptest.NewRequest("GET", "/", nil) // RemoteAddr 192.0.2.1
		r.Header.Set("Remote-User", name)
		u, err := a.ResolveUser(r)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	if u := ask("trader@example.com"); u == nil {
		t.Error("an e-mail address must be provisioned")
	}
	if u := ask("../../x"); u != nil {
		t.Errorf("provisioned %q", u.Username)
	}
	if _, err := q.CreateUser(t.Context(), models.CreateUserParams{Username: "old/name"}); err != nil {
		t.Fatal(err)
	}
	if u := ask("old/name"); u == nil {
		t.Error("a user from before the rule must still get in")
	}
}

// The forwarded host counts only while no public address is configured.
func TestCSRFPublicHost(t *testing.T) {
	r := httptest.NewRequest("POST", "http://journal.internal/x", nil)
	r.Header.Set("Origin", "https://journal.example.com")
	r.Header.Set("X-Forwarded-Host", "journal.example.com")
	c := NewCSRF([]byte("k"))
	if !c.sameOriginRequest(r) {
		t.Error("without external_url the forwarded host is the public one")
	}
	c.ExternalURL = "https://journal.example.com"
	if !c.sameOriginRequest(r) {
		t.Error("the configured address must be accepted")
	}
	r.Header.Set("Origin", "https://evil.example")
	r.Header.Set("X-Forwarded-Host", "evil.example")
	if c.sameOriginRequest(r) {
		t.Error("a forwarded host must not vouch for itself once external_url is set")
	}
}
