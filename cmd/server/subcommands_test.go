package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSplitConfigFlag(t *testing.T) {
	for _, c := range []struct {
		in    string
		path  string
		given bool
		rest  string
	}{
		{"users reset admin", "config.yaml", false, "users reset admin"},
		{"users reset admin -config x.yaml", "x.yaml", true, "users reset admin"},
		{"users reset admin --config x.yaml", "x.yaml", true, "users reset admin"},
		{"users -config=x.yaml add bob --admin --email=b@x", "x.yaml", true, "users add bob --admin --email=b@x"},
		{"--config=x.yaml users list", "x.yaml", true, "users list"},
		{"-config x.yaml -d", "x.yaml", true, "-d"},
		{"users list -config", "", true, "users list"},
	} {
		path, given, rest := splitConfigFlag(strings.Fields(c.in))
		if path != c.path || given != c.given || !reflect.DeepEqual(rest, strings.Fields(c.rest)) {
			t.Errorf("%q = %q %v %q", c.in, path, given, rest)
		}
	}
}

// A named config that is not there must stop the command: Load would fall
// back to defaults and the password would land in a new empty database.
func TestConfigMustExist(t *testing.T) {
	dir := t.TempDir()
	there := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(there, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := configMustExist(there, true); err != nil {
		t.Error(err)
	}
	if err := configMustExist("config.yaml", false); err != nil {
		t.Errorf("no flag: %v, want the defaults to apply", err)
	}
	for _, p := range []string{filepath.Join(dir, "nope.yaml"), ""} {
		if configMustExist(p, true) == nil {
			t.Errorf("%q accepted", p)
		}
	}
}

func TestRunHealthcheck(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("asked %s", r.URL.Path)
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	cfg := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfg, []byte("server:\n  port: "+u.Port()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runHealthcheck(cfg); err != nil {
		t.Errorf("healthy server: %v", err)
	}
	status = http.StatusServiceUnavailable
	if err := runHealthcheck(cfg); err == nil {
		t.Error("a 503 must fail the check")
	}
}

func TestMaxBody(t *testing.T) {
	h := maxBody(8, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		}
	}))
	for body, want := range map[string]int{"a=1": http.StatusOK, "a=1234567890": http.StatusRequestEntityTooLarge} {
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("%d bytes -> %d, want %d", len(body), rec.Code, want)
		}
	}
}
