package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// RemoteAddr is the Docker bridge, so logging it — or keying a per-IP limit on
// it — would bucket every visitor together. Only the entry our own proxy wrote
// is unforgeable, and it is the right-most one.
func TestClientIP(t *testing.T) {
	cases := []struct {
		name           string
		xff            string
		remoteAddr     string
		trustedProxies int
		want           string
	}{
		{"no header falls back to peer", "", "203.0.113.5:4444", 1, "203.0.113.5"},
		{"single proxy uses the last entry", "203.0.113.9", "10.0.0.1:1", 1, "203.0.113.9"},
		{"forged left-hand entry is ignored", "1.2.3.4, 203.0.113.9", "10.0.0.1:1", 1, "203.0.113.9"},
		{"two trusted proxies step further left", "203.0.113.9, 10.0.0.7", "10.0.0.1:1", 2, "203.0.113.9"},
		// The shape this deployment actually sees: Cloudflare writes the visitor
		// and Caddy appends the edge IP it peered with. Keying on the edge IP
		// would put every visitor in one bucket.
		{"cloudflare then caddy resolves the visitor", "198.51.100.23, 172.71.0.9", "10.0.0.1:1", 2, "198.51.100.23"},
		// Cloudflare appends rather than replaces, so a client-supplied entry
		// survives to the left of the real one and must stay ignored.
		{"forged entry ahead of cloudflare is ignored", "1.2.3.4, 198.51.100.23, 172.71.0.9", "10.0.0.1:1", 2, "198.51.100.23"},
		{"more trust than entries clamps to the first", "203.0.113.9", "10.0.0.1:1", 5, "203.0.113.9"},
		{"no trusted proxy ignores the header", "1.2.3.4", "10.0.0.1:1", 0, "10.0.0.1"},
		// The standard logs an address, never an address:port.
		{"port is stripped from the header entry", "203.0.113.9:51252", "10.0.0.1:1", 1, "203.0.113.9"},
		{"ipv6 peer keeps its brackets off", "", "[2001:db8::1]:4444", 1, "2001:db8::1"},
		{"bare ipv6 peer survives", "", "2001:db8::1", 1, "2001:db8::1"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.RemoteAddr = tc.remoteAddr
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if got := ClientIP(req, tc.trustedProxies); got != tc.want {
				t.Errorf("ClientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

// capture swaps the default logger for one writing into a buffer, so a test
// can assert on the bytes that would reach stdout.
func capture(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func decodeOne(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("want exactly one line, got %d:\n%s", len(lines), buf.String())
	}
	var o map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &o); err != nil {
		t.Fatalf("line is not JSON: %v\n%s", err, lines[0])
	}
	return o
}

// The envelope is a fleet-wide contract: field names, types and an uppercase
// level are what Loki queries and alerts are written against.
func TestMiddlewareRequestLine(t *testing.T) {
	buf := capture(t, slog.LevelInfo)

	h := Middleware(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("ok"))
	}))

	req := httptest.NewRequest(http.MethodGet, "/products?page=2", nil)
	req.RemoteAddr = "172.18.0.1:5000"
	req.Header.Set("X-Forwarded-For", "203.0.113.44")
	req.Header.Set("User-Agent", "Mozilla/5.0")
	req.Header.Set("Referer", "https://example.com/")
	h.ServeHTTP(httptest.NewRecorder(), req)

	o := decodeOne(t, buf)

	if o["level"] != "INFO" {
		t.Errorf("level = %v, want INFO", o["level"])
	}
	if o["msg"] != "request" {
		t.Errorf("msg = %v, want \"request\"", o["msg"])
	}
	if _, err := time.Parse(time.RFC3339Nano, o["time"].(string)); err != nil {
		t.Errorf("time %v is not RFC3339: %v", o["time"], err)
	}
	// Path carries no query string; the query is its own field, unprefixed.
	want := map[string]any{
		"method":     "GET",
		"path":       "/products",
		"query":      "page=2",
		"remote_ip":  "203.0.113.44",
		"user_agent": "Mozilla/5.0",
		"referer":    "https://example.com/",
	}
	for k, v := range want {
		if o[k] != v {
			t.Errorf("%s = %#v, want %#v", k, o[k], v)
		}
	}
	// status must be an integer, not a string, and duration must be in
	// milliseconds — both are asserted by the fleet verification script.
	if s, ok := o["status"].(float64); !ok || s != 201 {
		t.Errorf("status = %#v, want 201 as a number", o["status"])
	}
	if _, ok := o["duration_ms"].(float64); !ok {
		t.Errorf("duration_ms = %#v, want a number", o["duration_ms"])
	}
	if id, ok := o["request_id"].(string); !ok || id == "" {
		t.Errorf("request_id = %#v, want a non-empty string", o["request_id"])
	}
}

// A failure is its own event name so alerts do not have to regex a status
// range out of the normal request line.
func TestMiddlewareFailedRequest(t *testing.T) {
	buf := capture(t, slog.LevelInfo)

	h := Middleware(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Fail(r.Context(), errors.New("insert customer: connection refused"))
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/api/subscribe", nil))

	o := decodeOne(t, buf)
	if o["level"] != "ERROR" || o["msg"] != "request failed" {
		t.Errorf("got level=%v msg=%v, want ERROR / \"request failed\"", o["level"], o["msg"])
	}
	if o["error"] != "insert customer: connection refused" {
		t.Errorf("error = %v", o["error"])
	}
}

// A 4xx is normal traffic, not a service failure.
func TestMiddlewareClientErrorStaysInfo(t *testing.T) {
	buf := capture(t, slog.LevelInfo)

	h := Middleware(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusNotFound)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/missing", nil))

	o := decodeOne(t, buf)
	if o["level"] != "INFO" || o["msg"] != "request" {
		t.Errorf("got level=%v msg=%v, want INFO / \"request\"", o["level"], o["msg"])
	}
}

// A skipped path is polled on a timer; at INFO it would be pure noise.
func TestMiddlewareSkipsHealthAtInfo(t *testing.T) {
	buf := capture(t, slog.LevelInfo)

	h := Middleware(1, "/api/health")(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/health", nil))

	if buf.Len() != 0 {
		t.Errorf("health check logged at INFO: %s", buf.String())
	}
}

// Lines a handler emits mid-request must carry the same request_id as the
// request line, or they cannot be correlated in Loki.
func TestHandlerLogsInheritRequestID(t *testing.T) {
	buf := capture(t, slog.LevelInfo)

	h := Middleware(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		From(r.Context()).Info("email send failed", "to_domain", "example.com")
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d:\n%s", len(lines), buf.String())
	}
	ids := make([]string, 2)
	for i, l := range lines {
		var o map[string]any
		if err := json.Unmarshal([]byte(l), &o); err != nil {
			t.Fatalf("not JSON: %v", err)
		}
		ids[i], _ = o["request_id"].(string)
	}
	if ids[0] == "" || ids[0] != ids[1] {
		t.Errorf("request_id mismatch: %q vs %q", ids[0], ids[1])
	}
}
