package buzzrelay

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// The Google addresses FCM uses. Tests point an FCM at their own.
const (
	googleTokenURL = "https://oauth2.googleapis.com/token"
	fcmSendURL     = "https://fcm.googleapis.com/v1/projects/%s/messages:send"
	fcmScope       = "https://www.googleapis.com/auth/firebase.messaging"
)

// FCM sends buzzes through Firebase Cloud Messaging (the HTTP v1 API), as
// our Google project's service account. It asks Google for an access token
// with the account's key, and keeps it until shortly before it ends.
type FCM struct {
	project string
	email   string
	key     *rsa.PrivateKey
	client  *http.Client
	now     func() time.Time

	// TokenURL and SendURL are Google's; a test sets its own.
	TokenURL string
	SendURL  string

	mu      sync.Mutex
	access  string
	expires time.Time
}

// serviceAccount is the part of a Google service account's key file (the
// JSON the Google console gives) that FCM needs.
type serviceAccount struct {
	Type        string `json:"type"`
	ProjectID   string `json:"project_id"`
	PrivateKey  string `json:"private_key"`
	ClientEmail string `json:"client_email"`
}

// NewFCM returns an FCM sender for the service account's key file.
func NewFCM(keyFile []byte) (*FCM, error) {
	var sa serviceAccount
	if err := json.Unmarshal(keyFile, &sa); err != nil {
		return nil, fmt.Errorf("fcm: the key file is not JSON: %w", err)
	}
	if sa.Type != "service_account" || sa.ProjectID == "" || sa.ClientEmail == "" {
		return nil, errors.New("fcm: the key file is not a service account's")
	}
	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return nil, errors.New("fcm: the key file holds no private key")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("fcm: the private key: %w", err)
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("fcm: the private key is not RSA")
	}
	return &FCM{
		project: sa.ProjectID, email: sa.ClientEmail, key: key,
		client: &http.Client{Timeout: 10 * time.Second}, now: time.Now,
		TokenURL: googleTokenURL, SendURL: fmt.Sprintf(fcmSendURL, url.PathEscape(sa.ProjectID)),
	}, nil
}

type fcmMessage struct {
	Message struct {
		Token        string            `json:"token"`
		Notification *fcmNotification  `json:"notification,omitempty"`
		Data         map[string]string `json:"data,omitempty"`
		Android      struct {
			Priority string `json:"priority"`
		} `json:"android"`
	} `json:"message"`
}

type fcmNotification struct {
	Title string `json:"title"`
	Body  string `json:"body"`
}

// Send hands one buzz to FCM, at high priority so that it wakes a locked
// phone. With data, a data message: the app shows the buzz itself, in the
// waiter's language and with its own sound, once even when its open line
// brought the same event (GOO-39); the text goes with it as "text". Without,
// a notification titled "Goom Cafe", as before data.
func (f *FCM) Send(ctx context.Context, token, text string, data map[string]string) error {
	access, err := f.accessToken(ctx)
	if err != nil {
		return err
	}
	var m fcmMessage
	m.Message.Token = token
	if len(data) > 0 {
		m.Message.Data = make(map[string]string, len(data)+1)
		for k, v := range data {
			m.Message.Data[k] = v
		}
		m.Message.Data["text"] = text
	} else {
		m.Message.Notification = &fcmNotification{Title: "Goom Cafe", Body: text}
	}
	m.Message.Android.Priority = "HIGH"
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.SendURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+access)
	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("fcm: no answer: %w", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusOK {
		return nil
	}
	// A token Google no longer knows: 404 UNREGISTERED, or a token that is
	// not one at all: 400 INVALID_ARGUMENT, "The registration token is not a
	// valid FCM registration token". Another 400 is a fault of ours.
	if resp.StatusCode == http.StatusNotFound || strings.Contains(string(raw), "UNREGISTERED") ||
		(resp.StatusCode == http.StatusBadRequest && strings.Contains(strings.ToLower(string(raw)), "registration token")) {
		return ErrUnregistered
	}
	if resp.StatusCode == http.StatusUnauthorized {
		f.forget()
	}
	return fmt.Errorf("fcm: answered %d", resp.StatusCode)
}

// accessToken is the access token, asked of Google again a minute before
// the last one ends.
func (f *FCM) accessToken(ctx context.Context) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.access != "" && f.now().Before(f.expires.Add(-time.Minute)) {
		return f.access, nil
	}
	assertion, err := f.assertion()
	if err != nil {
		return "", err
	}
	form := url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
		"assertion":  {assertion},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := f.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fcm: no access token: %w", err)
	}
	defer resp.Body.Close()
	var got struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("fcm: Google refused the service account: %d", resp.StatusCode)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&got); err != nil || got.AccessToken == "" {
		return "", errors.New("fcm: Google gave no access token")
	}
	f.access, f.expires = got.AccessToken, f.now().Add(time.Duration(got.ExpiresIn)*time.Second)
	return f.access, nil
}

func (f *FCM) forget() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.access = ""
}

// assertion is the signed request for an access token: a JWT, RS256, of
// the service account, for FCM, for an hour.
func (f *FCM) assertion() (string, error) {
	now := f.now()
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	claims, err := json.Marshal(map[string]any{
		"iss": f.email, "scope": fcmScope, "aud": f.TokenURL,
		"iat": now.Unix(), "exp": now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", err
	}
	signed := header + "." + base64.RawURLEncoding.EncodeToString(claims)
	sum := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("fcm: sign: %w", err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}
