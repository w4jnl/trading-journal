package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/w4jnl/trading-journal/internal/models"
)

// schemaChecker compares a decoded JSON value with a schema of the OpenAPI
// document: types, nulls, enums, and keys the document does not name. It
// knows the few keywords the document uses.
type schemaChecker struct {
	schemas map[string]any
	errs    map[string]bool
}

func (c *schemaChecker) fail(path, format string, args ...any) {
	c.errs[path+": "+fmt.Sprintf(format, args...)] = true
}

func (c *schemaChecker) check(path string, v any, schema map[string]any) {
	if ref, ok := schema["$ref"].(string); ok {
		s, ok := c.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		if !ok {
			c.fail(path, "dangling %s", ref)
			return
		}
		c.check(path, v, s)
		return
	}
	for _, k := range []string{"oneOf", "anyOf"} {
		alts, ok := schema[k].([]any)
		if !ok {
			continue
		}
		var best map[string]bool
		for _, a := range alts {
			sub := &schemaChecker{schemas: c.schemas, errs: map[string]bool{}}
			sub.check(path, v, a.(map[string]any))
			if len(sub.errs) == 0 {
				return
			}
			if best == nil || len(sub.errs) < len(best) {
				best = sub.errs
			}
		}
		for e := range best {
			c.errs[e] = true
		}
		return
	}
	if parts := asList(schema["allOf"]); parts != nil {
		// One object described in pieces: put the pieces together first, or
		// each would call the others' keys undocumented.
		props := map[string]any{}
		for _, p := range append([]any{schema}, parts...) {
			m := p.(map[string]any)
			if ref, ok := m["$ref"].(string); ok {
				m, _ = c.schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
			}
			if own, ok := m["properties"].(map[string]any); ok {
				for k, v := range own {
					props[k] = v
				}
			}
		}
		schema = map[string]any{"type": "object", "properties": props}
	}
	var types []string
	switch t := schema["type"].(type) {
	case string:
		types = []string{t}
	case []any:
		for _, x := range t {
			types = append(types, x.(string))
		}
	default:
		return // free-form
	}
	got := ""
	switch x := v.(type) {
	case nil:
		got = "null"
	case bool:
		got = "boolean"
	case string:
		got = "string"
	case float64:
		got = "number"
		if x == float64(int64(x)) && slices.Contains(types, "integer") {
			got = "integer"
		}
	case []any:
		got = "array"
	case map[string]any:
		got = "object"
	}
	if !slices.Contains(types, got) {
		c.fail(path, "is %s, documented as %s", got, strings.Join(types, "|"))
		return
	}
	if enum := asList(schema["enum"]); enum != nil && !slices.Contains(enum, v) {
		c.fail(path, "%v is not one of %v", v, enum)
	}
	switch x := v.(type) {
	case []any:
		if items, ok := schema["items"].(map[string]any); ok {
			for _, e := range x {
				c.check(path+"[]", e, items)
			}
		}
	case map[string]any:
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			return
		}
		for k, e := range x {
			if p, ok := props[k].(map[string]any); ok {
				c.check(path+"."+k, e, p)
			} else {
				c.fail(path+"."+k, "is not documented")
			}
		}
	}
}

func asList(v any) []any { l, _ := v.([]any); return l }

// The OpenAPI document describes what the server sends: every read endpoint
// below is asked twice, on a day with trades, a position, a plan, notes and
// a balance, and on an empty journal, where the nulls are.
func TestAPIResponsesMatchOpenAPI(t *testing.T) {
	var doc struct {
		Paths      map[string]map[string]map[string]any `json:"paths"`
		Components struct {
			Schemas map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal(apiOpenAPISpec, &doc); err != nil {
		t.Fatal(err)
	}
	full := newPositionFixture(t)
	closeFixturePosition(t, full, 7261)
	if _, err := full.q.InsertExecution(full.ctx, models.InsertExecutionParams{AccountID: full.acct.ID, BrokerExecID: "OPEN", ImportMethod: "motivewave_csv",
		Symbol: "ESM6", SymbolRoot: "ES", Side: "buy", Qty: 1, Price: 7255, ExecTime: full.t0.Add(25 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	day := time.Date(full.t0.Year(), full.t0.Month(), full.t0.Day(), 0, 0, 0, 0, time.UTC)
	date := day.Format("2006-01-02")
	if err := full.q.UpsertBalanceAnchor(full.ctx, models.UpsertBalanceAnchorParams{AccountID: full.acct.ID, AnchorDate: day.AddDate(0, 0, -1), Balance: 50000}); err != nil {
		t.Fatal(err)
	}
	var tradeID int64
	if err := full.h.DB.QueryRow(`SELECT id FROM trades WHERE status = 'closed' LIMIT 1`).Scan(&tradeID); err != nil {
		t.Fatal(err)
	}
	post := func(path, body string) map[string]any {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1"+path, strings.NewReader(body)).WithContext(full.ctx)
		rec := httptest.NewRecorder()
		full.h.APIMux().ServeHTTP(rec, req)
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code >= 300 {
			t.Fatalf("POST %s = %d %s", path, rec.Code, rec.Body.String())
		}
		return out
	}
	strategy := post("/strategies", `{"name": "ORB", "body": "fade it", "checklist": ["range set"]}`)
	entry := post("/journal", fmt.Sprintf(`{"scope": "trade", "tradeId": %d, "body": "note", "tag": "bad", "strategyId": %v, "mistakes": ["fomo"]}`, tradeID, strategy["id"]))
	post("/journal", fmt.Sprintf(`{"scope": "day", "date": %q, "body": "day note", "mood": 4}`, date))
	post("/plan", fmt.Sprintf(`{"date": %q, "bias": "long", "maxTrades": 3, "stopTime": "11:30", "maxLoss": 500, "note": "levels"}`, date))

	empty := newPositionFixture(t)
	if _, err := empty.h.DB.Exec(`DELETE FROM executions; DELETE FROM accounts`); err != nil {
		t.Fatal(err)
	}

	ask := func(name string, fx *positionFixture, path, specPath string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1"+path, nil).WithContext(fx.ctx)
		rec := httptest.NewRecorder()
		fx.h.APIMux().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("%s GET %s = %d %s", name, path, rec.Code, rec.Body.String())
			return
		}
		var body any
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Errorf("%s GET %s: %v", name, path, err)
			return
		}
		op := doc.Paths[specPath]["get"]
		content, _ := op["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)
		js, _ := content["application/json"].(map[string]any)
		schema, ok := js["schema"].(map[string]any)
		if !ok {
			t.Errorf("%s: no 200 schema in the document", specPath)
			return
		}
		c := &schemaChecker{schemas: doc.Components.Schemas, errs: map[string]bool{}}
		c.check(specPath, body, schema)
		msgs := make([]string, 0, len(c.errs))
		for e := range c.errs {
			msgs = append(msgs, e)
		}
		sort.Strings(msgs)
		for _, m := range msgs {
			t.Errorf("%s: %s", name, m)
		}
	}
	for _, p := range []string{"/version", "/me", "/today", "/nudges", "/stats/daily", "/analytics/summary", "/strategies", "/journal", "/journal/labels",
		"/coach", "/plan", "/digest", "/trades", "/accounts", "/equity", "/positions"} {
		ask("full", full, p, p)
		ask("empty", empty, p, p)
	}
	ask("full", full, "/trades/"+strconv.FormatInt(tradeID, 10), "/trades/{id}")
	ask("full", full, fmt.Sprintf("/journal/%v", entry["id"]), "/journal/{id}")
	ask("full", full, fmt.Sprintf("/strategies/%v", strategy["id"]), "/strategies/{id}")
}

// Every route of the API mux is in the discovery index and the OpenAPI
// document with its method, and the other way round. The mux is read from
// its source: http.ServeMux does not list its patterns.
func TestAPIRoutesAreDocumented(t *testing.T) {
	src, err := os.ReadFile("api.go")
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{"GET /api/v1/events": true, "POST /api/v1/pair": true} // mounted in cmd/server/server.go
	for _, m := range regexp.MustCompile(`m\.HandleFunc\("([A-Z]+ /api/v1[^"]*)"`).FindAllStringSubmatch(string(src), -1) {
		routes[strings.TrimSuffix(m[1], "/{$}")] = true
	}
	delete(routes, "GET /api/v1")
	delete(routes, "GET /api/v1/openapi.json")
	if len(routes) < 50 {
		t.Fatalf("only %d routes read from api.go; did its form change?", len(routes))
	}
	index := map[string]bool{}
	for _, e := range apiIndexEndpoints {
		index[e["method"]+" "+e["path"]] = true
	}
	var spec struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(apiOpenAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	inSpec := map[string]bool{}
	for p, ops := range spec.Paths {
		for m := range ops {
			if m != "parameters" {
				inSpec[strings.ToUpper(m)+" /api/v1"+p] = true
			}
		}
	}
	for r := range routes {
		if !index[r] {
			t.Errorf("%s is missing from the discovery index", r)
		}
		if !inSpec[r] {
			t.Errorf("%s is missing from api_openapi.json", r)
		}
	}
	for r := range inSpec {
		if !routes[r] {
			t.Errorf("api_openapi.json documents %s, which is no route", r)
		}
	}
}
