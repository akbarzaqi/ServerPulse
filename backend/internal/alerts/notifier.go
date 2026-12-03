package alerts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const defaultTelegramBaseURL = "https://api.telegram.org"

// Notifier delivers alert lifecycle notifications (firing and recovery).
type Notifier interface {
	Send(ctx context.Context, evt AlertEvent) error
}

// NoopNotifier discards notifications when no external channel is configured.
type NoopNotifier struct{}

// Send implements Notifier without performing any network calls.
func (NoopNotifier) Send(_ context.Context, _ AlertEvent) error {
	return nil
}

// TelegramOption configures a TelegramNotifier.
type TelegramOption func(*TelegramNotifier)

// WithTelegramBaseURL overrides the Telegram Bot API base URL (e.g. for httptest.Server).
func WithTelegramBaseURL(baseURL string) TelegramOption {
	return func(t *TelegramNotifier) {
		if strings.TrimSpace(baseURL) != "" {
			t.baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
		}
	}
}

// WithTelegramHTTPClient sets a custom HTTP client for Telegram API requests.
func WithTelegramHTTPClient(client *http.Client) TelegramOption {
	return func(t *TelegramNotifier) {
		if client != nil {
			t.httpClient = client
		}
	}
}

// TelegramNotifier sends formatted alert notifications to a Telegram chat via Bot API.
type TelegramNotifier struct {
	botToken   string
	chatID     string
	baseURL    string
	httpClient *http.Client
}

// NewTelegramNotifier creates a TelegramNotifier with optional base URL and HTTP client overrides.
func NewTelegramNotifier(botToken, chatID string, opts ...TelegramOption) *TelegramNotifier {
	n := &TelegramNotifier{
		botToken:   strings.TrimSpace(botToken),
		chatID:     strings.TrimSpace(chatID),
		baseURL:    defaultTelegramBaseURL,
		httpClient: &http.Client{Timeout: 10 * time.Second},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(n)
		}
	}
	return n
}

type telegramSendPayload struct {
	ChatID string `json:"chat_id"`
	Text   string `json:"text"`
}

// Send posts a formatted alert message to Telegram's sendMessage endpoint.
func (t *TelegramNotifier) Send(ctx context.Context, evt AlertEvent) error {
	if t.botToken == "" || t.chatID == "" {
		return errors.New("telegram notifier: bot token and chat_id are required")
	}

	payload := telegramSendPayload{
		ChatID: t.chatID,
		Text:   formatAlertMessage(evt),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("telegram notifier: marshal payload: %w", err)
	}

	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", t.baseURL, t.botToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("telegram notifier: build request: %w", sanitizeTelegramError(err, t.botToken))
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("telegram notifier: send request: %w", sanitizeTelegramError(err, t.botToken))
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return fmt.Errorf("telegram notifier: unexpected status %d", resp.StatusCode)
	}
	return nil
}

func formatAlertMessage(evt AlertEvent) string {
	status := strings.ToUpper(evt.Status)
	if status == "" {
		status = "FIRING"
	}
	severity := strings.ToUpper(evt.Severity)
	if severity == "" {
		severity = "WARNING"
	}
	ts := evt.StartedAt.UTC()
	if evt.Status == StatusResolved && evt.ResolvedAt != nil {
		ts = evt.ResolvedAt.UTC()
	}
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	return fmt.Sprintf(
		"[%s][%s] ServerPulse Alert (%s)\nServer: %s\nMessage: %s\nTime: %s",
		status,
		severity,
		evt.Kind,
		evt.ServerID.String(),
		evt.Message,
		ts.Format(time.RFC3339),
	)
}

func sanitizeTelegramError(err error, botToken string) error {
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		cleaned := *urlErr
		cleaned.URL = ""
		if botToken != "" && strings.Contains(cleaned.Error(), botToken) {
			return errors.New(strings.ReplaceAll(cleaned.Error(), botToken, "[redacted]"))
		}
		return &cleaned
	}
	if botToken != "" && strings.Contains(err.Error(), botToken) {
		return errors.New(strings.ReplaceAll(err.Error(), botToken, "[redacted]"))
	}
	return err
}
