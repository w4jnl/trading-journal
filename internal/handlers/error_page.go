package handlers

import (
	"bytes"
	"net/http"
	"strings"
)

// ErrorPages turns the plain-text errors of the page handlers (http.Error,
// http.NotFound) into a page of the app when a person navigated there: one
// line of monospace on an empty screen offers no way back. Scripts, htmx
// and the API keep the bare text, which their callers show themselves.
func (h *Handlers) ErrorPages(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("Accept"), "text/html") || r.Header.Get("HX-Request") != "" {
			next.ServeHTTP(w, r)
			return
		}
		ew := &errorPageWriter{ResponseWriter: w}
		next.ServeHTTP(ew, r)
		if ew.status == 0 {
			return
		}
		title := "Something went wrong"
		text := strings.TrimSpace(ew.text.String())
		switch {
		case ew.status == http.StatusNotFound:
			title = "Not found"
			if text == "404 page not found" || text == "" {
				text = "There is nothing at this address. The item may have been deleted, or the feature is not set up on this server."
			}
		case ew.status == http.StatusForbidden:
			title = "Not allowed"
		case ew.status < http.StatusInternalServerError:
			title = "That did not work"
		default:
			text = "The server could not finish this request. The log has the details."
		}
		if text != "" {
			text = strings.ToUpper(text[:1]) + text[1:]
		}
		w.Header().Del("Content-Length")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(ew.status)
		h.renderPage(w, r, "error.html", map[string]any{"NavActive": "", "Title": title, "Text": text, "Status": ew.status, "BackHref": refererPath(r)})
	})
}

// refererPath is the page of this app the person came from, "" when unknown.
func refererPath(r *http.Request) string {
	ref := r.Header.Get("Referer")
	i := strings.Index(ref, "//"+r.Host+"/")
	if r.Host == "" || i < 0 {
		return ""
	}
	path := ref[i+2+len(r.Host):]
	if path == r.URL.RequestURI() {
		return ""
	}
	return path
}

// errorPageWriter holds back a plain-text error so the page can take its
// place; every other response passes through as it is written.
type errorPageWriter struct {
	http.ResponseWriter
	status  int // the held-back error, 0 while passing through
	started bool
	text    bytes.Buffer
}

func (w *errorPageWriter) WriteHeader(code int) {
	if !w.started && code >= http.StatusBadRequest && strings.HasPrefix(w.Header().Get("Content-Type"), "text/plain") {
		w.started, w.status = true, code
		return
	}
	w.started = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *errorPageWriter) Write(b []byte) (int, error) {
	w.started = true
	if w.status != 0 {
		return w.text.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the connection.
func (w *errorPageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
