package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/dukerupert/south-hills-coc/internal/logging"
)

type ContactRequest struct {
	Name              string `json:"name"`
	Email             string `json:"email"`
	Phone             string `json:"phone"`
	Message           string `json:"message"`
	Website           string `json:"website"`
	TurnstileResponse string `json:"cf-turnstile-response"`
}

type TurnstileVerifyResponse struct {
	Success bool `json:"success"`
}

type PostmarkEmail struct {
	From     string `json:"From"`
	To       string `json:"To"`
	Subject  string `json:"Subject"`
	TextBody string `json:"TextBody"`
	HtmlBody string `json:"HtmlBody"`
}

func (h *Handler) HandleContact(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == h.Config.AllowedOrigin {
		w.Header().Set("Access-Control-Allow-Origin", origin)
	}
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")

	if r.Method == "OPTIONS" {
		w.WriteHeader(http.StatusOK)
		return
	}

	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req ContactRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		sendJSON(w, http.StatusBadRequest, map[string]string{"error": "Invalid request body"})
		return
	}

	// Honeypot check — silently accept
	if req.Website != "" {
		sendJSON(w, http.StatusOK, map[string]string{"message": "Message sent successfully"})
		return
	}

	if strings.TrimSpace(req.Name) == "" {
		sendJSON(w, http.StatusBadRequest, map[string]string{"error": "Name is required"})
		return
	}
	if strings.TrimSpace(req.Email) == "" {
		sendJSON(w, http.StatusBadRequest, map[string]string{"error": "Email is required"})
		return
	}
	if strings.TrimSpace(req.Message) == "" {
		sendJSON(w, http.StatusBadRequest, map[string]string{"error": "Message is required"})
		return
	}

	// Verify Turnstile
	if h.Config.TurnstileSecret != "" {
		verified, err := verifyTurnstile(turnstileVerifyURL, req.TurnstileResponse, h.Config.TurnstileSecret)
		if err != nil {
			logging.Fail(r.Context(), fmt.Errorf("turnstile verify: %w", err))
			sendJSON(w, http.StatusInternalServerError, map[string]string{"error": "Verification failed"})
			return
		}
		if !verified {
			sendJSON(w, http.StatusBadRequest, map[string]string{"error": "Verification failed"})
			return
		}
	}

	if err := h.sendEmail(req); err != nil {
		logging.Fail(r.Context(), fmt.Errorf("send contact email: %w", err))
		sendJSON(w, http.StatusInternalServerError, map[string]string{"error": "Failed to send message"})
		return
	}

	sendJSON(w, http.StatusOK, map[string]string{"message": "Message sent successfully"})
}

func (h *Handler) HandleHealth(w http.ResponseWriter, r *http.Request) {
	sendJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

const turnstileVerifyURL = "https://challenges.cloudflare.com/turnstile/v0/siteverify"

func verifyTurnstile(verifyURL, token, secret string) (bool, error) {
	// The token is visitor input. PostForm encodes it, so it can't smuggle a
	// second "secret" or any other parameter into the request.
	resp, err := http.PostForm(verifyURL, url.Values{
		"secret":   {secret},
		"response": {token},
	})
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()

	var result TurnstileVerifyResponse
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		return false, err
	}
	return result.Success, nil
}

// contactEmail builds the message sent to the office. Every field is typed by a
// stranger, so each is escaped before it goes into the HTML body.
func contactEmail(from, to string, req ContactRequest) PostmarkEmail {
	return PostmarkEmail{
		From:    from,
		To:      to,
		Subject: fmt.Sprintf("Contact Form: Message from %s", req.Name),
		TextBody: fmt.Sprintf("New contact form submission:\n\nName: %s\nEmail: %s\nPhone: %s\n\nMessage:\n%s\n",
			req.Name, req.Email, req.Phone, req.Message),
		HtmlBody: fmt.Sprintf(`<h2>New Contact Form Submission</h2>
<p><strong>Name:</strong> %s</p>
<p><strong>Email:</strong> <a href="mailto:%s">%s</a></p>
<p><strong>Phone:</strong> %s</p>
<h3>Message:</h3>
<p>%s</p>`,
			html.EscapeString(req.Name),
			// Path-escaped too, so "?bcc=..." can't add headers to a reply.
			html.EscapeString(url.PathEscape(req.Email)), html.EscapeString(req.Email),
			html.EscapeString(req.Phone),
			strings.ReplaceAll(html.EscapeString(req.Message), "\n", "<br>")),
	}
}

func (h *Handler) sendEmail(req ContactRequest) error {
	if h.Config.PostmarkToken == "" || h.Config.FromEmail == "" || h.Config.ToEmail == "" {
		return fmt.Errorf("email configuration not set")
	}

	email := contactEmail(h.Config.FromEmail, h.Config.ToEmail, req)

	body, err := json.Marshal(email)
	if err != nil {
		return err
	}

	httpReq, err := http.NewRequest("POST", "https://api.postmarkapp.com/email", bytes.NewReader(body))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Accept", "application/json")
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Postmark-Server-Token", h.Config.PostmarkToken)

	resp, err := (&http.Client{}).Do(httpReq)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		respBody, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("postmark error: %s", string(respBody))
	}
	return nil
}

func sendJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
