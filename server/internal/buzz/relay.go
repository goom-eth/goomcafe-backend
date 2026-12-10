package buzz

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"goomcafe.et/server/internal/platform/logx"
)

// Relay sends buzzes through the buzz relay (relay/README.md): POST
// /v1/buzzes, with the cafe's buzz key. It never puts the token or the key
// in an error.
type Relay struct {
	url    string
	key    logx.Secret
	client *http.Client
}

// NewRelay returns the relay at url ("https://buzz.goomcafe.et"), reached
// with the cafe's key.
func NewRelay(url string, key logx.Secret) *Relay {
	return &Relay{url: url, key: key, client: &http.Client{Timeout: sendTimeout}}
}

type relayBuzz struct {
	Token string `json:"token"`
	Text  string `json:"text"`
}

// Send hands one buzz to the relay. The relay answers 202 once Google took
// it.
func (r *Relay) Send(ctx context.Context, token, text string) error {
	body, err := json.Marshal(relayBuzz{Token: token, Text: text})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url+"/v1/buzzes", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("the relay's address: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.key.Reveal())
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("the relay did not answer: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("the relay answered %d", resp.StatusCode)
	}
	return nil
}
