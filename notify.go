package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ntfy sends push notifications through ntfy (https://ntfy.sh). Anyone who knows the
// topic can read it, so messages hold counts only: never amounts or merchants.
type ntfy struct {
	url      string // server and topic, e.g. https://ntfy.sh/TOPIC
	clickURL string // opened when the notification is tapped
	client   *http.Client
}

func newNtfy(server, topic, clickURL string) *ntfy {
	return &ntfy{
		url:      strings.TrimSuffix(server, "/") + "/" + topic,
		clickURL: clickURL,
		client:   &http.Client{Timeout: 30 * time.Second},
	}
}

func (n *ntfy) send(ctx context.Context, title, message string) error {
	req, err := http.NewRequestWithContext(ctx, "POST", n.url, strings.NewReader(message))
	if err != nil {
		return err
	}
	req.Header.Set("Title", title)
	req.Header.Set("Tags", "banana")
	if n.clickURL != "" {
		req.Header.Set("Click", n.clickURL)
	}
	resp, err := n.client.Do(req)
	if err != nil {
		// The error names the URL, which holds the topic: leave it out.
		return fmt.Errorf("send notification: %w", errorsWithoutURL(err))
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("ntfy answered %s", resp.Status)
	}
	return nil
}

// newTransactionsMessage says how many transactions came in and how many need a category.
func newTransactionsMessage(bank string, added, uncategorized int) (string, string) {
	title := fmt.Sprintf("%d new from %s", added, bank)
	if added == 1 {
		title = "1 new transaction from " + bank
	}
	msg := fmt.Sprintf("%d to categorize.", uncategorized)
	if uncategorized == 0 {
		msg = "Everything has a category."
	}
	return title, msg
}

// errorsWithoutURL keeps the cause of an HTTP client error but not its URL.
func errorsWithoutURL(err error) error {
	var uerr *url.Error
	if errors.As(err, &uerr) {
		return uerr.Err
	}
	return err
}
