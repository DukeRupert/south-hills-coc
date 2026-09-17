// Package logging implements the fleet structured logging standard: one JSON
// object per line on stdout, nothing else.
//
// Logs are shipped by Alloy to a shared Loki instance, so the format is a
// contract rather than a local preference. slog's JSON handler already emits
// RFC3339-with-nanos `time`, uppercase `level` and `msg`, which is the whole
// envelope; this package adds the request fields and the plumbing that keeps
// request_id on every line emitted while serving a request.
package logging

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

type ctxKey int

const (
	requestIDKey ctxKey = iota
	errorKey
)

// Init installs the JSON logger as the slog default and routes the standard
// library's log package through it, so a stray log.Printf in a dependency
// still lands as JSON instead of splitting the stream into two formats.
func Init(debug bool) {
	level := slog.LevelInfo
	if debug {
		level = slog.LevelDebug
	}
	h := slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			// slog gives `level` uppercase and `time` as RFC3339 with nanos
			// already, but stamps it in the machine's local zone. The standard
			// is UTC, and a fleet of mixed offsets makes cross-service
			// correlation in Loki guesswork.
			if len(groups) == 0 && a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
				a.Value = slog.TimeValue(a.Value.Time().UTC())
			}
			return a
		},
	})
	slog.SetDefault(slog.New(h))
	// slog.SetDefault already redirects log.Print* through the handler; drop
	// the stdlib timestamp prefix so it does not end up inside msg.
	log.SetFlags(0)
}

// ServerErrorLog returns the *log.Logger to hand to http.Server.ErrorLog.
// Without it the server writes plain text to stderr for things like a TLS
// handshake failure or a panic in a handler.
func ServerErrorLog() *log.Logger {
	return slog.NewLogLogger(slog.Default().Handler(), slog.LevelError)
}

// RequestID returns the id assigned to this request, or "" outside one.
func RequestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

// From returns a logger carrying this request's id. Every line emitted while
// serving a request should come from here so it can be correlated with the
// one "request" line the middleware writes at the end.
func From(ctx context.Context) *slog.Logger {
	if id := RequestID(ctx); id != "" {
		return slog.Default().With("request_id", id)
	}
	return slog.Default()
}

// Fail records an error against the in-flight request. The middleware turns a
// request with a recorded error into a "request failed" line at ERROR. Use it
// for failures the handler has already turned into a 5xx.
func Fail(ctx context.Context, err error) {
	if holder, ok := ctx.Value(errorKey).(*errorHolder); ok && err != nil {
		holder.err = err
	}
}

type errorHolder struct{ err error }

// Middleware logs exactly one line per request and puts a request id into the
// context. skip lists paths that are logged at DEBUG instead of INFO — the
// health check is polled on a timer and is pure noise at INFO.
func Middleware(trustedProxies int, skip ...string) func(http.Handler) http.Handler {
	quiet := make(map[string]bool, len(skip))
	for _, p := range skip {
		quiet[p] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			holder := &errorHolder{}
			ctx := context.WithValue(r.Context(), requestIDKey, newRequestID())
			ctx = context.WithValue(ctx, errorKey, holder)
			r = r.WithContext(ctx)

			rec := &recorder{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(rec, r)

			attrs := []any{
				"request_id", RequestID(ctx),
				"method", r.Method,
				"path", r.URL.Path,
				"query", r.URL.RawQuery,
				"status", rec.status,
				"duration_ms", float64(time.Since(start).Microseconds()) / 1000,
				"remote_ip", ClientIP(r, trustedProxies),
				"user_agent", r.UserAgent(),
				"referer", r.Referer(),
			}

			switch {
			case rec.status >= 500 || holder.err != nil:
				// A failed request is its own event name, not a status range
				// to be regexed out of the normal one.
				if holder.err != nil {
					attrs = append(attrs, "error", holder.err.Error())
				}
				slog.ErrorContext(ctx, "request failed", attrs...)
			case quiet[r.URL.Path]:
				slog.DebugContext(ctx, "request", attrs...)
			default:
				slog.InfoContext(ctx, "request", attrs...)
			}
		})
	}
}

// recorder captures the status code for the request line. It forwards the
// optional interfaces net/http hands a handler: Flush matters because the
// calendar endpoints stream, and ReadFrom is what makes http.ServeFile use
// sendfile for static assets.
type recorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *recorder) WriteHeader(status int) {
	if r.wroteHeader {
		return
	}
	r.wroteHeader = true
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *recorder) Write(b []byte) (int, error) {
	r.wroteHeader = true
	return r.ResponseWriter.Write(b)
}

func (r *recorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *recorder) ReadFrom(src io.Reader) (int64, error) {
	r.wroteHeader = true
	if rf, ok := r.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(r.ResponseWriter, src)
}

func newRequestID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Never expected; a duplicate id is better than a dropped request.
		return "0000000000000000"
	}
	return hex.EncodeToString(b[:])
}

// ClientIP resolves the real client address behind the reverse proxy.
//
// RemoteAddr is the Docker bridge peer — the same value for every visitor —
// so the real address has to come from X-Forwarded-For. Take the *right-most*
// entry, which is the one our own trusted proxy wrote; everything to its left
// was supplied by the caller and can be forged. trustedProxies says how many
// hops of ours to step back over: 2 here, for Cloudflare -> Caddy.
//
// Today Caddy runs with trusted_proxies unset and replaces the header rather
// than appending, so there is only ever one entry and the position does not
// bite. That flips the moment trusted_proxies is configured, which is why the
// parsing is written from the right now.
func ClientIP(r *http.Request, trustedProxies int) string {
	xff := r.Header.Get("X-Forwarded-For")
	if xff != "" && trustedProxies > 0 {
		parts := strings.Split(xff, ",")
		idx := len(parts) - trustedProxies
		if idx < 0 {
			idx = 0
		}
		if ip := stripPort(strings.TrimSpace(parts[idx])); ip != "" {
			return ip
		}
	}
	return stripPort(r.RemoteAddr)
}

// stripPort drops a trailing :port, leaving bare IPv4 and IPv6 addresses (and
// anything unparseable) untouched.
func stripPort(addr string) string {
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	return strings.Trim(addr, "[]")
}
