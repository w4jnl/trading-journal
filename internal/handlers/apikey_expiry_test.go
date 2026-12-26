package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestAPIKeyCreateExpiry(t *testing.T) {
	fx := newPositionFixture(t)
	create := func(name, expires string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/settings/api-keys",
			strings.NewReader(url.Values{"name": {name}, "expires": {expires}}.Encode())).WithContext(fx.ctx)
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		fx.h.APIKeyCreate(rec, req)
		return rec
	}
	for name, days := range map[string]string{"forever": "never", "old form": "", "month": "30"} {
		if rec := create(name, days); rec.Code != http.StatusOK {
			t.Fatalf("%s = %d", name, rec.Code)
		}
	}
	if rec := create("odd", "-5"); rec.Code != http.StatusBadRequest {
		t.Errorf("a made-up expiry = %d, want 400", rec.Code)
	}
	keys, err := fx.q.ListAPIKeysForUser(fx.ctx, fx.uid)
	if err != nil || len(keys) != 3 {
		t.Fatalf("keys = %d, %v", len(keys), err)
	}
	for _, k := range keys {
		if k.Name != "month" {
			if k.ExpiresAt != nil {
				t.Errorf("%s expires %v", k.Name, k.ExpiresAt)
			}
			continue
		}
		if k.ExpiresAt == nil || time.Until(*k.ExpiresAt).Round(24*time.Hour) != 30*24*time.Hour {
			t.Errorf("month expires %v", k.ExpiresAt)
		}
	}
	// A key past its date says so on the page.
	if _, err := fx.h.DB.Exec(`UPDATE api_keys SET expires_at = ? WHERE name = 'month'`, time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	fx.h.SettingsPage(rec, httptest.NewRequest(http.MethodGet, "/settings", nil).WithContext(fx.ctx))
	if n := strings.Count(rec.Body.String(), `<span class="pill">expired</span>`); n != 1 {
		t.Errorf("%d keys shown expired, want 1", n)
	}
}
