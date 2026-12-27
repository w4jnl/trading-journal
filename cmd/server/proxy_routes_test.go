package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/w4jnl/trading-journal/internal/config"
	"github.com/w4jnl/trading-journal/internal/models"
)

// The whole route tree behind a proxy that signs users in on the pages and
// lets the machine paths through: which routes ask for the proxy secret, and
// that no address reaches the identity headers around it.
func TestProxySecretRoutes(t *testing.T) {
	const secret = "s3cret-value-for-the-test"
	for _, configured := range []string{"", secret} {
		t.Run("secret="+configured, func(t *testing.T) {
			dir := t.TempDir()
			cfg, err := config.Load(filepath.Join(dir, "none.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			on := true
			cfg.Database.Path = filepath.Join(dir, "t.db")
			cfg.Imports.Root = filepath.Join(dir, "imports")
			cfg.OIDashboards.Root = filepath.Join(dir, "oi")
			cfg.Backup.Dir, cfg.Backup.Enabled = filepath.Join(dir, "backups"), false
			cfg.MarketData.Source = ""
			cfg.MCP.OAuth.Enabled, cfg.MCP.OAuth.Issuer = &on, "https://journal.example.com"
			cfg.Auth.Mode = "proxy"
			cfg.Auth.Proxy.TrustedProxies = []string{"192.0.2.1"} // httptest's RemoteAddr
			cfg.Auth.Proxy.AutoProvision = true
			cfg.Auth.Proxy.Secret = configured
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			a, err := newApp(t.Context(), cfg, filepath.Join(dir, "none.yaml"), "")
			if err != nil {
				t.Fatal(err)
			}
			defer a.close()
			h, err := a.routes(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ask := func(method, path, sent string) int {
				r := httptest.NewRequest(method, path, strings.NewReader("{}"))
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Remote-User", "mallory")
				r.Header.Set("Remote-Groups", "admin")
				if sent != "" {
					r.Header.Set("X-Auth-Proxy-Secret", sent)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w.Code
			}

			// Machine paths: the same answer whatever the secret says.
			for _, tc := range []struct {
				method, path string
				want         int
			}{
				{"GET", "/healthz", 200},
				{"GET", "/static/css/app.css", 200},
				{"GET", "/api/v1/trades", 401}, // no API key
				{"GET", "/api/v1/events", 401},
				{"POST", "/api/v1/pair", 400}, // no code
				{"POST", "/mcp", 401},
				{"POST", "/oauth/token", 400},
				{"POST", "/oauth/register", 400},
				{"GET", "/.well-known/oauth-authorization-server", 200},
				{"GET", "/.well-known/oauth-protected-resource", 200},
				{"GET", "/.well-known/oauth-protected-resource/mcp", 200},
				// No route of their own: gone before the identity headers count.
				{"GET", "/mcp/x", 404},
				{"GET", "/mcpx", 404},
				{"GET", "/mcp/%2e%2e/journal", 404},
				{"GET", "/oauth/token/x", 404},
				{"GET", "/oauth/authorize/x", 404},
				{"GET", "/.well-known/oauth-protected-resource/x", 404},
				{"GET", "/.well-known/oauth-authorization-serverx", 404},
			} {
				for _, sent := range []string{"", "wrong", secret} {
					if got := ask(tc.method, tc.path, sent); got != tc.want {
						t.Errorf("%s %s with secret %q = %d, want %d", tc.method, tc.path, sent, got, tc.want)
					}
				}
			}
			q := models.New(a.conn)
			if _, err := q.GetUserByUsername(t.Context(), "mallory"); err == nil {
				t.Fatal("a machine path provisioned a user from the headers")
			}

			// Pages, the OAuth consent page among them.
			for _, path := range []string{"/journal", "/oauth/authorize"} {
				for _, sent := range []string{"", "wrong", secret} {
					refused := ask("GET", path, sent) == 401
					if want := configured != "" && sent != secret; refused != want {
						t.Errorf("GET %s with secret %q refused = %v, want %v", path, sent, refused, want)
					}
				}
			}
		})
	}
}
