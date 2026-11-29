package notify

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"nofx/logger"
	"nofx/security"
)

// Default Cloudflare Email Sending account/sender (override via EMAIL_* env).
const (
	defaultEmailAccountID = "ef10fe0fd05b5f5bb71ad1a505b970fb"
	defaultEmailFrom      = "welcome@email.deepbrain.dpdns.org.deepbrain.dpdns.org"
)

// Email sends notifications through the Cloudflare Email Sending API
// (POST /accounts/{id}/email/sending/send, bearer-token auth).
type Email struct {
	token     string
	accountID string
	from      string
	to        []string
	client    *http.Client
}

// NewEmail creates an email notifier. Token and at least one recipient must
// be non-empty for anything to be sent.
func NewEmail(token, accountID, from string, to []string) *Email {
	if accountID == "" {
		accountID = defaultEmailAccountID
	}
	if from == "" {
		from = defaultEmailFrom
	}
	recipients := make([]string, 0, len(to))
	for _, addr := range to {
		if addr = strings.TrimSpace(addr); addr != "" {
			recipients = append(recipients, addr)
		}
	}
	return &Email{
		token:     strings.TrimSpace(token),
		accountID: accountID,
		from:      from,
		to:        recipients,
		client:    security.SafeHTTPClient(15 * time.Second),
	}
}

// Enabled reports whether the notifier has the required configuration.
func (e *Email) Enabled() bool {
	return e != nil && e.token != "" && len(e.to) > 0
}

// emailTradeMessage is the plain-text trade body prepared by the trader:
// Telegram Markdown emphasis is flattened for email display.
func (e *Email) SendTrade(subject, body string) error {
	return e.Send(subject, body, flattenMarkdown(body))
}

// Send delivers one email to all configured recipients.
func (e *Email) Send(subject, html, text string) error {
	if !e.Enabled() {
		return nil
	}

	payload := map[string]any{
		"from":    e.from,
		"to":      e.to,
		"subject": subject,
	}
	if html != "" {
		payload["html"] = html
	}
	if text != "" {
		payload["text"] = text
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("email encode: %w", err)
	}

	endpoint := fmt.Sprintf("https://api.cloudflare.com/client/v4/accounts/%s/email/sending/send", e.accountID)
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("email build request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+e.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := e.client.Do(req)
	if err != nil {
		return fmt.Errorf("email send: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return fmt.Errorf("email read response: %w", err)
	}

	var envelope struct {
		Success bool `json:"success"`
		Errors  []struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"errors"`
		Result struct {
			MessageID         string   `json:"message_id"`
			Delivered         []string `json:"delivered"`
			Queued            []string `json:"queued"`
			PermanentBounces  []string `json:"permanent_bounces"`
			SuppressedEmails  []string `json:"suppressed_recipients"`
		} `json:"result"`
	}
	if err := json.Unmarshal(respBody, &envelope); err != nil {
		return fmt.Errorf("email decode response (status %d): %w", resp.StatusCode, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 || !envelope.Success {
		msg := "unknown error"
		if len(envelope.Errors) > 0 {
			msg = fmt.Sprintf("code %d: %s", envelope.Errors[0].Code, envelope.Errors[0].Message)
		}
		return fmt.Errorf("email send failed (status %d): %s", resp.StatusCode, msg)
	}

	logger.Infof("📧 [Email] %q → %s", subject, strings.Join(append(envelope.Result.Delivered, envelope.Result.Queued...), ", "))
	if len(envelope.Result.PermanentBounces) > 0 {
		logger.Warnf("⚠️ [Email] permanent bounces: %s", strings.Join(envelope.Result.PermanentBounces, ", "))
	}
	return nil
}

// flattenMarkdown strips Telegram emphasis markers so the text reads
// naturally in an email client.
func flattenMarkdown(s string) string {
	return strings.NewReplacer("*", "", "`", "").Replace(s)
}
