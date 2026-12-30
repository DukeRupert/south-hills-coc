package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dukerupert/south-hills-coc/internal/config"
	"github.com/dukerupert/south-hills-coc/internal/handlers"
)

func testMux(t *testing.T) (*config.Config, *http.ServeMux) {
	t.Helper()
	t.Setenv("TEMPLATE_DIR", filepath.Join("..", "..", "templates"))
	t.Setenv("STATIC_DIR", filepath.Join("..", "..", "static"))
	t.Setenv("ICAL_FEED_URL", "")
	cfg := config.Load()
	// Never let a test reach Turnstile or Postmark.
	cfg.TurnstileSecret, cfg.PostmarkToken = "", ""
	return cfg, routes(cfg, handlers.New(cfg))
}

func do(mux http.Handler, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func TestRoutes(t *testing.T) {
	cfg, mux := testMux(t)
	cases := []struct {
		path     string
		status   int
		location string
	}{
		{"/", 200, ""},
		{"/visit/", 200, ""},
		{"/about/", 200, ""},
		{"/about/doctrine/", 200, ""},
		{"/about/leadership/", 200, ""},
		{"/ministries/", 200, ""},
		{"/events/", 200, ""},
		{"/contact/", 200, ""},
		{"/api/health", 200, ""},
		{"/visit", 301, "/visit/"},
		{"/give", 302, cfg.GivingURL},
		{"/give/", 302, cfg.GivingURL},
		{"/live", 302, cfg.YouTubeLiveURL},
		{"/live/", 302, cfg.YouTubeLiveURL},
		{"/newsletter/subscribe", 303, "/newsletter/"},
		{"/nope", 404, ""},
		{"/visit/nope", 404, ""},
	}
	for _, c := range cases {
		rec := do(mux, "GET", c.path, "")
		if rec.Code != c.status || rec.Header().Get("Location") != c.location {
			t.Errorf("GET %s = %d %q, want %d %q", c.path, rec.Code, rec.Header().Get("Location"), c.status, c.location)
		}
	}
}

func TestNotFoundPageLeadsBack(t *testing.T) {
	_, mux := testMux(t)
	body := do(mux, "GET", "/nope", "").Body.String()
	for _, want := range []string{`href="/visit/"`, `content="noindex"`, "</html>"} {
		if !strings.Contains(body, want) {
			t.Errorf("404 page missing %q", want)
		}
	}
	if strings.Contains(body, `rel="canonical"`) {
		t.Error("404 page claims a canonical URL")
	}
}

// A short question must get past validation. With no email credentials the
// send itself then fails, which is a 500 rather than a 400.
func TestContactAcceptsShortMessage(t *testing.T) {
	_, mux := testMux(t)
	post := func(msg string) int {
		return do(mux, "POST", "/api/contact", `{"name":"A","email":"a@example.com","message":"`+msg+`"}`).Code
	}
	if got := post("What time is church?"); got != http.StatusInternalServerError {
		t.Errorf("short message = %d, want 500 from the unconfigured mailer", got)
	}
	if got := post("  "); got != http.StatusBadRequest {
		t.Errorf("blank message = %d, want 400", got)
	}
}

func TestHomeIsUsableWithoutTheCalendar(t *testing.T) {
	cfg, mux := testMux(t)
	body := do(mux, "GET", "/", "").Body.String()
	for _, want := range []string{
		"This Sunday, ", cfg.YouTubeLiveURL, "tithe.ly", `href="/visit/"`, `href="/about/doctrine/"`,
		"10:30 AM", "Lance Love", "</html>",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("home page missing %q", want)
		}
	}
	if strings.Contains(body, "Coming up") {
		t.Error("home page shows an empty Coming up section")
	}
}

// Portraits on the Visit page come from the leadership data by naming
// convention, so a new elder without a thumbnail would show a broken image.
func TestVisitPageImagesExist(t *testing.T) {
	_, mux := testMux(t)
	body := do(mux, "GET", "/visit/", "").Body.String()
	if !strings.Contains(body, "</html>") {
		t.Fatal("visit page did not render fully")
	}
	srcs := regexp.MustCompile(`src="(/static/images/[^"]+)"`).FindAllStringSubmatch(body, -1)
	thumbs := 0
	for _, m := range srcs {
		if strings.Contains(m[1], "-thumb") {
			thumbs++
		}
		if code := do(mux, "GET", m[1], "").Code; code != http.StatusOK {
			t.Errorf("GET %s = %d", m[1], code)
		}
	}
	if thumbs == 0 {
		t.Error("no portraits on the visit page")
	}
}
