package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"strings"
	"time"

	"github.com/w4jnl/trading-journal/internal/auth"
	"github.com/w4jnl/trading-journal/internal/config"
	"github.com/w4jnl/trading-journal/internal/handlers"
	"github.com/w4jnl/trading-journal/internal/oauth"
)

// statusRecorder captures the response status for debug logging. It forwards
// Flush so the MCP streamable-HTTP (SSE) transport keeps working when wrapped.
type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.wrote = true
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	s.wrote = true
	return s.ResponseWriter.Write(b)
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// recoverAndLog is the outermost middleware: a handler panic becomes a
// logged 500 with a stack instead of a dropped connection (net/http's
// default only logs it), and any response that took over a second or ended
// in a 5xx gets one Warn line - the request log the HTML routes never had.
// http.ErrAbortHandler is re-panicked, as the contract requires.
func recoverAndLog(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if p := recover(); p != nil {
				if p == http.ErrAbortHandler {
					panic(p)
				}
				slog.Error("panic serving request", "method", r.Method, "path", r.URL.Path,
					"panic", fmt.Sprint(p), "stack", string(debug.Stack()))
				if !rec.wrote {
					http.Error(rec, "internal server error", http.StatusInternalServerError)
				}
				return
			}
			if dur := time.Since(start); rec.status >= 500 || dur > time.Second {
				slog.Warn("request", "method", r.Method, "path", r.URL.Path,
					"status", rec.status, "dur", dur.String())
			}
		}()
		next.ServeHTTP(rec, r)
	})
}

// noWriteDeadline lifts the server's WriteTimeout for one route. The MCP
// transport holds a streamable-HTTP (SSE) response open for as long as the
// client keeps the session; the 120 s server default would sever it.
func noWriteDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = http.NewResponseController(w).SetWriteDeadline(time.Time{})
		next.ServeHTTP(w, r)
	})
}

// noMachinePaths answers 404 for a path under /mcp, /oauth/ or /.well-known/
// that has no route of its own. A reverse proxy lets those prefixes past its
// sign-in for the MCP clients, so falling through to the pages would run the
// identity-header check on a request the proxy never authenticated.
// /oauth/authorize is a page and stays behind the sign-in.
func noMachinePaths(pages http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		if p != "/oauth/authorize" && (strings.HasPrefix(p, "/mcp") ||
			strings.HasPrefix(p, "/oauth/") || strings.HasPrefix(p, "/.well-known/")) {
			http.NotFound(w, r)
			return
		}
		pages.ServeHTTP(w, r)
	})
}

// maxBody bounds a request body. The MCP library reads the whole body into
// memory, and an MCP key is the credential that lives in the most places.
func maxBody(n int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, n)
		next.ServeHTTP(w, r)
	})
}

// endStreamsAt ends a long-lived GET stream (the phone's events, an MCP
// listener) when the server shuts down. http.Server.Shutdown waits for open
// responses, and these never finish by themselves: without this one phone
// uses up the whole shutdown window. Requests that do work (an MCP call) are
// left to finish.
func endStreamsAt(shutdown context.Context, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			next.ServeHTTP(w, r)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		defer context.AfterFunc(shutdown, cancel)()
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// contentSecurityPolicy lets scripts run from 'self' and from inline blocks
// that carry the request's nonce, nothing else; styles keep 'unsafe-inline'
// for the templates' style attributes. Rendered markdown is sanitized on the
// server first (see handlers.renderMarkdown). Scripts and styles load from
// 'self' only - htmx, uPlot, and lightweight-charts are
// vendored under web/static/vendor/ (embedded in the binary), so no CDN hosts
// are needed and a CDN outage can't take the app down. img-src allows https:
// because journal markdown may embed external images and the sanitizer
// deliberately preserves http(s) <img> tags - the two layers must agree.
// frame-ancestors/base-uri/object-src/form-action add clickjacking and
// injection protections independent of inline handling.
//
// form-action is 'self' plus any configured cross-origin SSO logout target
// (proxy mode's auth.proxy.logout_url): the sign-out form POSTs to /logout
// which 303-redirects to the identity provider, and a browser enforces
// form-action against that final redirect origin - without it listed the
// logout navigation is blocked and sign-out silently does nothing.
func buildContentSecurityPolicy(logoutOrigin, nonce string) string {
	formAction := "form-action 'self'"
	if logoutOrigin != "" {
		formAction += " " + logoutOrigin
	}
	// Scripts: same-origin files plus this response's nonce. No
	// 'unsafe-inline': every inline <script> a template renders carries
	// nonce="{{$.Nonce}}", htmx stamps the same nonce on scripts it swaps in
	// (inlineScriptNonce), and on* attributes are gone (inline_handlers.js).
	// Styles keep 'unsafe-inline' for the style="" attributes.
	return "default-src 'self'; " +
		"script-src 'self' 'nonce-" + nonce + "'; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: https:; " +
		"font-src 'self'; " +
		"connect-src 'self'; " +
		"frame-ancestors 'none'; " +
		"base-uri 'self'; " +
		formAction + "; " +
		"object-src 'none'"
}

// cspOrigin reduces a URL to its scheme://host origin (a valid CSP source),
// dropping path/query. Empty when the URL is blank, relative (same-origin -
// already covered by 'self'), or unparseable.
func cspOrigin(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// oiFileCSP governs the /oi/file/ subtree: self-contained HTML dashboards
// produced by an external pipeline and displayed inside a same-origin <iframe>
// on /oi (plus their PDF twins). The files are inert HTML+CSS - one <style>
// block, inline style attributes, data:-URI images, zero <script> tags - so
// this policy is STRICTER than the app's (default-src 'none' blocks all script
// execution outright, guarding against a compromised pipeline injecting JS)
// while still permitting the same-origin framing the /oi page needs.
const oiFileCSP = "default-src 'none'; " +
	"img-src 'self' data:; " +
	"style-src 'unsafe-inline'; " +
	"frame-ancestors 'self'"

// securityHeaders sets defense-in-depth response headers on every response.
// HSTS is intentionally omitted: this process commonly runs plain HTTP behind a
// TLS-terminating reverse proxy, which is the correct place to own HSTS.
//
// The policy choice keys on the CLEANED request path: this middleware wraps the
// ServeMux, which canonicalizes dirty paths (e.g. /oi/file/../../dashboard)
// with a 301 only AFTER we run, so matching on the raw path would stamp the
// relaxed headers onto that redirect.
func securityHeaders(logoutOrigin string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nonce := newScriptNonce()
		frameOptions, csp := "DENY", buildContentSecurityPolicy(logoutOrigin, nonce)
		if strings.HasPrefix(path.Clean(r.URL.Path), "/oi/file/") {
			frameOptions, csp = "SAMEORIGIN", oiFileCSP
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("X-Frame-Options", frameOptions)
		h.Set("Content-Security-Policy", csp)
		next.ServeHTTP(w, r.WithContext(handlers.WithNonce(r.Context(), nonce)))
	})
}

// newScriptNonce is 128 random bits, base64 (the CSP nonce alphabet).
func newScriptNonce() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("crypto/rand: " + err.Error()) // the kernel RNG is gone; nothing sane to serve
	}
	return base64.StdEncoding.EncodeToString(b[:])
}

// oauthConfig converts the YAML block into the oauth package's resolved config
// (seconds -> durations; tri-state consent resolved).
func oauthConfig(o config.MCPOAuth) oauth.Config {
	return oauth.Config{
		Issuer:               o.IssuerURL(),
		Consent:              o.ConsentRequired(),
		AccessTokenTTL:       time.Duration(o.AccessTokenTTLSec) * time.Second,
		RefreshTokenTTL:      time.Duration(o.RefreshTokenTTLSec) * time.Second,
		CodeTTL:              time.Duration(o.CodeTTLSec) * time.Second,
		AllowedRedirectHosts: o.AllowedRedirectHosts,
	}
}

// staticCacheHeaders sets the cache policy for embedded /static assets. With
// a release build the asset URLs carry ?v=<assetVersion> (see the assetVer
// template func), so the content behind a URL never changes: a year-long
// immutable cache is correct and an ETag lets a stale-but-present copy
// revalidate with a 304 (http.ServeContent honours a pre-set ETag). A
// development build ("dev" or a dirty checkout) has no stable version, so
// its assets are served no-cache. Cutting asset requests matters here
// because each one otherwise pays the reverse proxy's forward-auth round trip.
// Assets referenced without ?v= (fonts from app.css url(), the vendored
// chart library) must change filename when their content changes.
func staticCacheHeaders(assetVersion string, next http.Handler) http.Handler {
	etag := ""
	if assetVersion != "" {
		etag = `"` + assetVersion + `"`
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if etag == "" {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("ETag", etag)
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		next.ServeHTTP(w, r)
	})
}

// debugHTTP logs each API/MCP request (method, path, status, duration, user) at
// debug level. Mounted inside the key-auth chain so the user is resolved; a
// near no-op when debug logging is off.
func debugHTTP(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !slog.Default().Enabled(r.Context(), slog.LevelDebug) {
			next.ServeHTTP(w, r)
			return
		}
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		user := ""
		if u := auth.UserFrom(r.Context()); u != nil {
			user = u.Username
		}
		slog.Debug("api request", "method", r.Method, "path", r.URL.Path,
			"status", rec.status, "dur", time.Since(start).String(), "user", user)
	})
}
