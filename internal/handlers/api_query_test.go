package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpgo "github.com/mark3labs/mcp-go/mcp"
)

// A filter the API does not understand is refused by name; what the pages
// and the phone send passes.
func TestAPIListsRefuseUnknownFilters(t *testing.T) {
	fx := newPositionFixture(t)
	closeFixturePosition(t, fx, 7261)
	get := func(path string) (int, string) {
		rec := httptest.NewRecorder()
		fx.h.APIMux().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil).WithContext(fx.ctx))
		return rec.Code, rec.Body.String()
	}
	for path, names := range map[string]string{
		"/trades?from=2026-13-45":               "from",
		"/trades?from=2026-05-02&to=2026-05-01": "before",
		"/trades?direction=sideways":            "direction",
		"/trades?outcome=lucky":                 "outcome",
		"/trades?account_id=abc":                "account_id",
		"/trades?filter=acc:x":                  "filter",
		"/trades?filter=nonsense":               "filter",
		"/trades?sort=bogus":                    "sort",
		"/trades?page=-1":                       "page",
		"/journal?scope=bogus":                  "scope",
		"/journal?scope=day&scope=bogus":        "scope",
		"/journal?tag=great":                    "tag",
		"/journal?strategy=orb":                 "strategy",
		"/journal?mistake=nope":                 "mistake",
		"/journal?from=yesteryear":              "from",
		"/journal?limit=0":                      "limit",
	} {
		if code, body := get(path); code != http.StatusBadRequest || !strings.Contains(body, names) {
			t.Errorf("GET %s = %d %s, want a 400 about %s", path, code, body, names)
		}
	}
	for _, path := range []string{
		"/trades", "/trades?from=today&to=today&page=1", "/trades?direction=&outcome=&page=", "/trades?account_id=1&sort=net&dir=asc&show_retired=1&refresh=0",
		"/trades?filter=type:live&filter=acc:3&horizon=scalp&risk=past-stop", "/trades?page=99",
		"/journal?limit=50&offset=0", "/journal?scope=day&scope=week&tag=untagged&strategy=none&mistake=none", "/journal?limit=5000",
	} {
		if code, body := get(path); code != http.StatusOK {
			t.Errorf("GET %s = %d %s", path, code, body)
		}
	}
	post := func(body string) int {
		rec := httptest.NewRecorder()
		fx.h.APIMux().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/v1/journal/prepare-day", strings.NewReader(body)).WithContext(fx.ctx))
		return rec.Code
	}
	if c := post(`{"date": `); c != http.StatusBadRequest {
		t.Errorf("prepare-day with a broken body = %d, want 400 (not another day)", c)
	}
	if c := post(""); c != http.StatusOK {
		t.Errorf("prepare-day without a body = %d, want the default day", c)
	}
}

// The MCP tools read the same rules: dates and enums are checked, a named id
// works under the name the other tools use, and the journal pages.
func TestMCPArguments(t *testing.T) {
	fx := newPositionFixture(t)
	closeFixturePosition(t, fx, 7261)
	var tradeID int64
	if err := fx.h.DB.QueryRow(`SELECT id FROM trades LIMIT 1`).Scan(&tradeID); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"first", "second"} {
		if _, err := fx.h.DB.Exec(`INSERT INTO journal_entries (user_id, entry_date, body, scope) VALUES (?, '2026-05-0'||?||' 00:00:00 +0000 UTC', ?, 'day')`, fx.uid, len(body), body); err != nil {
			t.Fatal(err)
		}
	}
	type tool = func(args map[string]any) (*mcpgo.CallToolResult, error)
	trades := func(a map[string]any) (*mcpgo.CallToolResult, error) { return fx.h.mcpListTrades(fx.ctx, mcpReq(a)) }
	journal := func(a map[string]any) (*mcpgo.CallToolResult, error) { return fx.h.mcpListJournal(fx.ctx, mcpReq(a)) }
	trade := func(a map[string]any) (*mcpgo.CallToolResult, error) { return fx.h.mcpGetTrade(fx.ctx, mcpReq(a)) }
	for _, c := range []struct {
		name  string
		tool  tool
		args  map[string]any
		wants string // part of the error, "" for success
	}{
		{"trades by keyword", trades, map[string]any{"day": "today"}, ""},
		{"trades junk date", trades, map[string]any{"from": "last week"}, "bad from"},
		{"trades junk direction", trades, map[string]any{"direction": "up"}, "expected long, short"},
		{"journal by keyword", journal, map[string]any{"day": "yesterday"}, ""},
		{"journal junk date", journal, map[string]any{"to": "2026-02-31"}, "bad to"},
		{"journal junk scope", journal, map[string]any{"scope": "month"}, "bad scope"},
		{"journal unknown label", journal, map[string]any{"mistake": "nope"}, "unknown mistake"},
		{"trade by id", trade, map[string]any{"id": float64(tradeID)}, ""},
		{"trade by tradeId", trade, map[string]any{"tradeId": float64(tradeID)}, ""},
		{"trade without id", trade, map[string]any{}, "a trade id, from list_trades"},
	} {
		res, err := c.tool(c.args)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		text := res.Content[0].(mcpgo.TextContent).Text
		if res.IsError != (c.wants != "") || !strings.Contains(text, c.wants) {
			t.Errorf("%s: error=%v %s, want %q", c.name, res.IsError, text, c.wants)
		}
	}
	read := func(args map[string]any) (items []map[string]any) {
		t.Helper()
		res, err := journal(args)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Items []map[string]any `json:"items"`
			Page  map[string]int   `json:"page"`
		}
		if err := json.Unmarshal([]byte(res.Content[0].(mcpgo.TextContent).Text), &out); err != nil || out.Page["count"] != len(out.Items) {
			t.Fatalf("%v: %v %v", args, out.Page, err)
		}
		return out.Items
	}
	a, b := read(map[string]any{"limit": float64(1)}), read(map[string]any{"limit": float64(1), "offset": float64(1)})
	if len(a) != 1 || len(b) != 1 || a[0]["id"] == b[0]["id"] {
		t.Errorf("two pages of one = %v and %v, want two different notes", a, b)
	}
	// An end date alone is a filter too.
	if got := read(map[string]any{"to": "2026-05-05"}); len(got) != 1 || got[0]["snippet"] != "first" {
		t.Errorf("up to 5 May = %v, want the first note only", got)
	}
}

func mcpReq(args map[string]any) mcpgo.CallToolRequest {
	r := mcpgo.CallToolRequest{}
	r.Params.Arguments = args
	return r
}
