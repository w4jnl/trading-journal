package handlers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/w4jnl/trading-journal/internal/auth"
)

// Over a real loopback connection: what the MCP library refuses by default
// and this server must take. A proxy on the same machine passes the public
// host name on, and a strategy's images make a request of many megabytes.
func TestMCPTransportDefaults(t *testing.T) {
	fx := newPositionFixture(t)
	mcp := fx.h.MCPHandler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcp.ServeHTTP(w, r.WithContext(auth.WithUser(r.Context(), auth.UserFrom(fx.ctx))))
	}))
	defer srv.Close()
	for _, c := range []struct{ name, host, pad string }{
		{"behind a local proxy", "journal.example.com", ""},
		{"nine megabytes", "", strings.Repeat("x", 9<<20)},
	} {
		body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"server_info","arguments":{"pad":"` + c.pad + `"}}}`
		req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Host = c.host
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		out, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if res.StatusCode != http.StatusOK || !strings.Contains(string(out), "toolNames") {
			t.Errorf("%s = %d %.200s", c.name, res.StatusCode, out)
		}
	}
}
