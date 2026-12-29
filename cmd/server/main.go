package main

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/joho/godotenv"

	"github.com/dukerupert/south-hills-coc/internal/config"
	"github.com/dukerupert/south-hills-coc/internal/handlers"
	"github.com/dukerupert/south-hills-coc/internal/logging"
	"github.com/dukerupert/south-hills-coc/internal/mailer"
	"github.com/dukerupert/south-hills-coc/internal/newsletter"
)

func main() {
	// Load .env file if present (does not override existing env vars)
	_ = godotenv.Load()

	cfg := config.Load()

	// JSON on stdout, nothing else, before anything can log. See
	// internal/logging: the format is a fleet-wide contract, not a preference.
	logging.Init(cfg.IsDev())

	h := handlers.New(cfg)

	// Newsletter subscriber list. The database lives on a mounted volume; the
	// directory may not exist on a fresh deployment.
	if err := os.MkdirAll(filepath.Dir(cfg.NewsletterDBPath), 0o755); err != nil {
		fatal("startup failed", "reason", "create newsletter data directory", "error", err.Error())
	}
	store, err := newsletter.Open(cfg.NewsletterDBPath)
	if err != nil {
		fatal("startup failed", "reason", "open newsletter database", "error", err.Error())
	}
	defer store.Close()

	var m mailer.Mailer
	if cfg.PostmarkServerToken != "" && cfg.NewsletterFromAddress != "" {
		m = mailer.NewPostmark(cfg.PostmarkServerToken, cfg.NewsletterFromName, cfg.NewsletterFromAddress)
	} else {
		// No credentials: log the message (including the confirmation link)
		// instead of sending it. This is the development path.
		slog.Warn("mailer not configured",
			"detail", "Postmark credentials absent; newsletter emails are logged, not sent")
		m = mailer.Logger{}
	}
	h.SetNewsletter(store, m)

	mux := routes(cfg, h)

	// One access-log line per request, with a request id the handlers inherit.
	// /api/health is polled on a timer, so it drops to DEBUG rather than
	// filling Loki with a line a minute.
	srv := &http.Server{
		Addr:    ":" + cfg.Port,
		Handler: logging.Middleware(cfg.TrustedProxyCount, "/api/health")(mux),
		// Without this the server writes plain text to stderr for a bad
		// request line or a handler panic, breaking the one-format rule.
		ErrorLog: logging.ServerErrorLog(),
	}

	slog.Info("server starting", "addr", srv.Addr, "env", cfg.AppEnv)
	if err := srv.ListenAndServe(); err != nil {
		fatal("server stopped", "error", err.Error())
	}
}

// routes registers every handler. Separate from main so tests can exercise the
// real route table.
func routes(cfg *config.Config, h *handlers.Handler) *http.ServeMux {
	mux := http.NewServeMux()

	// Static files. Serves both the fingerprinted name a template emits and the
	// plain name, with Cache-Control set to match; see internal/handlers/assets.go.
	mux.Handle("GET /static/", h.StaticHandler())

	// Favicon and root-level static files. These are requested by their fixed
	// well-known paths, so they cannot be fingerprinted.
	mux.HandleFunc("GET /favicon.ico", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(cfg.StaticDir, "favicon.ico"))
	})
	mux.HandleFunc("GET /robots.txt", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, filepath.Join(cfg.StaticDir, "robots.txt"))
	})
	mux.HandleFunc("GET /sitemap.xml", h.Sitemap)

	// Pages
	page(mux, "/", h.Home)
	page(mux, "/visit/", h.Visit)
	page(mux, "/about/", h.About)
	page(mux, "/about/leadership/", h.Leadership)
	page(mux, "/about/doctrine/", h.Doctrine)
	page(mux, "/ministries/", h.Ministries)
	page(mux, "/calendar/", h.Calendar)
	page(mux, "/reserve/", h.Reserve)
	page(mux, "/events/", h.Events)
	page(mux, "/contact/", h.Contact)

	// Short addresses for the bulletin and for saying aloud. Temporary
	// redirects: the giving provider or channel may change, and a browser
	// caches a 301 indefinitely.
	shortLink(mux, "/give", cfg.GivingURL)
	shortLink(mux, "/live", cfg.YouTubeLiveURL)

	// htmx endpoints
	mux.HandleFunc("GET /calendar/events", h.CalendarEvents)
	mux.HandleFunc("GET /calendar/feed", h.CalendarFeed)
	mux.HandleFunc("POST /reserve", h.HandleReserve)

	// Newsletter. The GET routes render a page and do not mutate; the POST
	// routes act. Mail-provider link scanners prefetch URLs found in email
	// bodies, so a GET that unsubscribed or confirmed would fire without a
	// human ever clicking.
	page(mux, "/newsletter/", h.Newsletter)
	mux.HandleFunc("POST /newsletter/subscribe", h.HandleNewsletterSubscribe)
	// The signup result is served at this URL, so a revisit arrives as a GET.
	mux.Handle("GET /newsletter/subscribe", http.RedirectHandler("/newsletter/", http.StatusSeeOther))
	mux.HandleFunc("GET /newsletter/confirm", h.NewsletterConfirm)
	mux.HandleFunc("POST /newsletter/confirm", h.HandleNewsletterConfirm)
	mux.HandleFunc("GET /newsletter/unsubscribe", h.NewsletterUnsubscribe)
	mux.HandleFunc("POST /newsletter/unsubscribe", h.HandleNewsletterUnsubscribe)
	// RFC 8058. POSTed by the recipient's mail provider, never by a browser
	// with a session — it cannot carry a CSRF token.
	mux.HandleFunc("POST /newsletter/unsubscribe/one-click", h.HandleNewsletterOneClick)

	// API
	mux.HandleFunc("/api/contact", h.HandleContact)
	mux.HandleFunc("GET /api/health", h.HandleHealth)

	// Everything else. Registered without a method because "GET /" would
	// conflict with the method-less /api/contact pattern.
	mux.HandleFunc("/", h.NotFound)

	return mux
}

// fatal logs a structured failure and exits. log.Fatalf would write plain text
// to stderr and split the stream into two formats.
func fatal(msg string, args ...any) {
	slog.Error(msg, args...)
	os.Exit(1)
}

// page registers a GET handler for a path. For paths with trailing slashes,
// it also redirects the non-trailing-slash version. The match is exact, so an
// unknown path under a page is a 404 rather than a duplicate of that page.
func page(mux *http.ServeMux, path string, handler http.HandlerFunc) {
	if path == "/" {
		mux.HandleFunc("GET /{$}", handler)
		return
	}
	mux.HandleFunc("GET "+path+"{$}", handler)
	if strings.HasSuffix(path, "/") {
		trimmed := strings.TrimSuffix(path, "/")
		mux.HandleFunc("GET "+trimmed, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, path, http.StatusMovedPermanently)
		})
	}
}

// shortLink redirects path, with or without a trailing slash, to target. An
// empty target registers nothing, leaving the path a 404.
func shortLink(mux *http.ServeMux, path, target string) {
	if target == "" {
		return
	}
	redirect := http.RedirectHandler(target, http.StatusFound)
	mux.Handle("GET "+path, redirect)
	mux.Handle("GET "+path+"/{$}", redirect)
}
