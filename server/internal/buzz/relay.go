package buzz

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"goomcafe.et/server/internal/platform/logx"
)

// ErrTokenGone is the relay's 410: Google says the token is no longer a
// phone's (the app was removed, or gave a new one). The app gives its token
// again when it signs in.
var ErrTokenGone = errors.New("the relay answered 410: the phone's token is no longer valid")

// Relay sends buzzes through the buzz relay (relay/README.md): POST
// /v1/buzzes, with the cafe's buzz key. It never puts the token or the key
// in an error.
type Relay struct {
	url    string
	key    func(context.Context) (logx.Secret, error)
	client *http.Client
}

// NewRelay returns the relay at url ("https://buzz.goomcafe.et"). key gives
// the cafe's key there at each send: the stored one (package keys).
func NewRelay(url string, key func(context.Context) (logx.Secret, error)) *Relay {
	return &Relay{url: url, key: key, client: &http.Client{Timeout: sendTimeout}}
}

type relayBuzz struct {
	Token string            `json:"token"`
	Text  string            `json:"text"`
	Data  map[string]string `json:"data,omitempty"`
}

// Send hands one buzz to the relay. The relay answers 202 once Google took
// it. With data, Google sends the app a data message, which the app shows
// itself; without, a notification (relay/README.md).
func (r *Relay) Send(ctx context.Context, token, text string, data map[string]string) error {
	key, err := r.key(ctx)
	if err != nil {
		return fmt.Errorf(`the buzz key ("goomcafe keys set buzz"): %w`, err)
	}
	body, err := json.Marshal(relayBuzz{Token: token, Text: text, Data: data})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url+"/v1/buzzes", bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("the relay's address: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+key.Reveal())
	resp, err := r.client.Do(req)
	if err != nil {
		return fmt.Errorf("the relay did not answer: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusGone {
		return ErrTokenGone
	}
	if resp.StatusCode != http.StatusAccepted {
		return fmt.Errorf("the relay answered %d", resp.StatusCode)
	}
	return nil
}
