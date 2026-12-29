package handlers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

func TestContactEmailEscapesHTML(t *testing.T) {
	const tag = `<a href="https://evil.test">x</a>`
	got := contactEmail("from@example.test", "to@example.test", ContactRequest{
		Name:    "N" + tag,
		Email:   `e@example.com?bcc=z@evil.test"><b>`,
		Phone:   "P" + tag,
		Message: "Tom & Ann\nline two " + tag,
	})

	for _, bad := range []string{`<a href="https://evil.test"`, "<b>", "mailto:e@example.com?bcc"} {
		if strings.Contains(got.HtmlBody, bad) {
			t.Errorf("HTML body contains unescaped %q:\n%s", bad, got.HtmlBody)
		}
	}
	if !strings.Contains(got.HtmlBody, "Tom &amp; Ann<br>line two") {
		t.Errorf("line breaks or escaping lost:\n%s", got.HtmlBody)
	}
	// Plain text has no markup to escape and must stay readable.
	if !strings.Contains(got.TextBody, "Tom & Ann\nline two "+tag) {
		t.Errorf("text body altered:\n%s", got.TextBody)
	}
}

func TestContactEmailKeepsOrdinaryAddress(t *testing.T) {
	got := contactEmail("f", "t", ContactRequest{Name: "A", Email: "jo+church@example.com", Message: "Hi"})
	if want := `<a href="mailto:jo+church@example.com">jo+church@example.com</a>`; !strings.Contains(got.HtmlBody, want) {
		t.Errorf("HTML body missing %q:\n%s", want, got.HtmlBody)
	}
}

func TestVerifyTurnstileEncodesToken(t *testing.T) {
	var got url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		got = r.PostForm
		w.Write([]byte(`{"success":true}`))
	}))
	defer srv.Close()

	const token = "abc&secret=theirs&x=1+2%20"
	ok, err := verifyTurnstile(srv.URL, token, "ours")
	if err != nil || !ok {
		t.Fatalf("verifyTurnstile = %v, %v; want true, nil", ok, err)
	}
	if want := (url.Values{"secret": {"ours"}, "response": {token}}); !reflect.DeepEqual(got, want) {
		t.Errorf("form = %v, want %v", got, want)
	}
}
