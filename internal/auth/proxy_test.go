package auth

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/w4jnl/trading-journal/internal/db/dbtest"
	"github.com/w4jnl/trading-journal/internal/models"
)

// With a secret configured the identity headers count only next to it, and a
// request without it neither creates a user nor changes one.
func TestProxySecret(t *testing.T) {
	const header, secret, forged = "X-Auth-Proxy-Secret", "s3cret-value-for-the-test", "forged-value-for-the-test"
	const trusted, elsewhere = "192.0.2.1:1234", "198.51.100.7:1234"
	for _, tc := range []struct {
		name             string
		configured, sent string
		remote           string
		want             bool
	}{
		{"no secret configured", "", "", trusted, true},
		{"no secret configured, one sent", "", forged, trusted, true},
		{"no secret configured, untrusted address", "", "", elsewhere, false},
		{"missing", secret, "", trusted, false},
		{"wrong", secret, forged, trusted, false},
		{"prefix", secret, secret[:10], trusted, false},
		{"right", secret, secret, trusted, true},
		{"right, untrusted address", secret, secret, elsewhere, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug})))
			defer slog.SetDefault(old)

			q := models.New(dbtest.Open(t, "test"))
			mail := "alice@example.com"
			if _, err := q.CreateUser(t.Context(), models.CreateUserParams{Username: "alice", Email: &mail}); err != nil {
				t.Fatal(err)
			}
			a, err := NewProxyAuth(nil, q, ProxyAuthOptions{
				UserHeader: "Remote-User", EmailHeader: "Remote-Email", GroupsHeader: "Remote-Groups", AdminGroup: "admin",
				TrustedProxies: []string{"192.0.2.0/24"}, AutoProvision: true,
				Secret: tc.configured, SecretHeader: header,
			})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"alice", "mallory"} {
				r := httptest.NewRequest("GET", "/journal", nil)
				r.RemoteAddr = tc.remote
				r.Header.Set("Remote-User", name)
				r.Header.Set("Remote-Email", "new@example.com")
				r.Header.Set("Remote-Groups", "admin")
				if tc.sent != "" {
					r.Header.Set(header, tc.sent)
				}
				u, err := a.ResolveUser(r)
				if err != nil {
					t.Fatal(err)
				}
				if (u != nil) != tc.want {
					t.Errorf("%s: resolved %v, want signed in = %v", name, u, tc.want)
				}
			}

			alice, err := q.GetUserByUsername(t.Context(), "alice")
			if err != nil {
				t.Fatal(err)
			}
			if refreshed := *alice.Email != mail || alice.IsAdmin != 0; refreshed != tc.want {
				t.Errorf("alice's profile refreshed = %v, want %v", refreshed, tc.want)
			}
			if _, err := q.GetUserByUsername(t.Context(), "mallory"); (err == nil) != tc.want {
				t.Errorf("mallory provisioned = %v, want %v", err == nil, tc.want)
			}
			if s := log.String(); strings.Contains(s, secret) || strings.Contains(s, forged) || strings.Contains(s, header) {
				t.Errorf("the log gives the secret or its header away:\n%s", s)
			}
			if warned := strings.Contains(log.String(), "proxy secret"); warned != (tc.configured != "" && tc.remote == trusted && !tc.want) {
				t.Errorf("secret warning logged = %v:\n%s", warned, log.String())
			}
		})
	}
	if _, err := NewProxyAuth(nil, nil, ProxyAuthOptions{UserHeader: "Remote-User", TrustedProxies: []string{"192.0.2.1"}, Secret: secret}); err == nil {
		t.Error("a secret without a header name must be refused")
	}
}
