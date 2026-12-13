package buzzrelay

import (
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
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGoogle is Google's token and FCM addresses: it checks the service
// account's signature and the access token, and remembers the messages.
type fakeGoogle struct {
	t   *testing.T
	pub *rsa.PublicKey

	mu       sync.Mutex
	logins   int
	messages []fcmMessage
	answer   int    // FCM's status; 0 is 200
	reply    string // FCM's body
}

func (g *fakeGoogle) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil || r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
		w.WriteHeader(400)
		return
	}
	parts := strings.Split(r.Form.Get("assertion"), ".")
	if len(parts) != 3 {
		w.WriteHeader(400)
		return
	}
	sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if rsa.VerifyPKCS1v15(g.pub, crypto.SHA256, sum[:], sig) != nil {
		w.WriteHeader(401)
		return
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var claims map[string]any
	_ = json.Unmarshal(raw, &claims)
	if claims["iss"] != "relay@goom-cafe.iam.gserviceaccount.com" || claims["scope"] != fcmScope {
		w.WriteHeader(401)
		return
	}
	g.mu.Lock()
	g.logins++
	g.mu.Unlock()
	_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "access-1", "expires_in": 3600, "token_type": "Bearer"})
}

func (g *fakeGoogle) send(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer access-1" {
		w.WriteHeader(401)
		return
	}
	var m fcmMessage
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		w.WriteHeader(400)
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.messages = append(g.messages, m)
	if g.answer != 0 {
		w.WriteHeader(g.answer)
		_, _ = w.Write([]byte(g.reply))
		return
	}
	_, _ = w.Write([]byte(`{"name":"projects/goom-cafe/messages/1"}`))
}

func newFCM(t *testing.T) (*FCM, *fakeGoogle, *time.Time) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	file, _ := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "goom-cafe",
		"client_email": "relay@goom-cafe.iam.gserviceaccount.com",
		"private_key":  string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	f, err := NewFCM(file)
	if err != nil {
		t.Fatal(err)
	}
	if f.SendURL != "https://fcm.googleapis.com/v1/projects/goom-cafe/messages:send" {
		t.Errorf("the send address: %s", f.SendURL)
	}
	g := &fakeGoogle{t: t, pub: &key.PublicKey}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", g.token)
	mux.HandleFunc("POST /send", g.send)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	f.TokenURL, f.SendURL = srv.URL+"/token", srv.URL+"/send"
	now := time.Date(2026, 12, 10, 17, 0, 0, 0, time.UTC)
	f.now = func() time.Time { return now }
	return f, g, &now
}

// FCM signs in as the service account once an hour, and sends a
// notification that wakes a locked phone.
func TestFCM(t *testing.T) {
	f, g, now := newFCM(t)
	ctx := context.Background()
	for range 2 {
		if err := f.Send(ctx, "tok-dawit", "Table 7: new order", nil); err != nil {
			t.Fatal(err)
		}
	}
	if g.logins != 1 || len(g.messages) != 2 {
		t.Fatalf("%d logins, %d messages", g.logins, len(g.messages))
	}
	m := g.messages[0].Message
	if m.Token != "tok-dawit" || m.Notification == nil || m.Notification.Title != "Goom Cafe" || m.Notification.Body != "Table 7: new order" ||
		m.Data != nil || m.Android.Priority != "HIGH" {
		t.Errorf("the message: %+v", m)
	}

	// With data: a data message the app shows itself, with the text in it,
	// and no notification for Android to show as well.
	data := map[string]string{"event_id": "1042", "kind": "new_order", "table_id": "t-7", "table_name": "T7", "count": "1"}
	if err := f.Send(ctx, "tok-dawit", "Table 7: new order", data); err != nil {
		t.Fatal(err)
	}
	m = g.messages[2].Message
	want := map[string]string{"event_id": "1042", "kind": "new_order", "table_id": "t-7", "table_name": "T7", "count": "1", "text": "Table 7: new order"}
	if m.Notification != nil || !reflect.DeepEqual(m.Data, want) || m.Android.Priority != "HIGH" {
		t.Errorf("a data message: %+v", m)
	}
	if len(data) != 5 {
		t.Errorf("the caller's data was changed: %v", data)
	}

	// Near the end of the hour, it signs in again.
	*now = now.Add(59*time.Minute + time.Second)
	if err := f.Send(ctx, "tok-dawit", "Table 7: bill please", nil); err != nil {
		t.Fatal(err)
	}
	if g.logins != 2 {
		t.Errorf("%d logins after an hour", g.logins)
	}

	// A token Google no longer knows; Google down.
	g.answer, g.reply = 404, `{"error":{"status":"NOT_FOUND","details":[{"errorCode":"UNREGISTERED"}]}}`
	if err := f.Send(ctx, "tok-old", "Table 7: new order", nil); !errors.Is(err, ErrUnregistered) {
		t.Errorf("an unknown token: %v", err)
	}
	g.answer, g.reply = 400, `{"error":{"code":400,"message":"The registration token is not a valid FCM registration token","status":"INVALID_ARGUMENT"}}`
	if err := f.Send(ctx, "not-a-token", "Table 7: new order", nil); !errors.Is(err, ErrUnregistered) {
		t.Errorf("not a token at all: %v", err)
	}
	g.answer, g.reply = 400, `{"error":{"code":400,"message":"Invalid JSON payload received.","status":"INVALID_ARGUMENT"}}`
	if err := f.Send(ctx, "tok-dawit", "Table 7: new order", nil); err == nil || errors.Is(err, ErrUnregistered) {
		t.Errorf("a message of ours Google refuses: %v", err)
	}
	g.answer, g.reply = 503, ""
	if err := f.Send(ctx, "tok-dawit", "Table 7: new order", nil); err == nil || errors.Is(err, ErrUnregistered) {
		t.Errorf("Google down: %v", err)
	}
}

func TestAKeyFileMustBeAServiceAccounts(t *testing.T) {
	for name, file := range map[string]string{
		"not JSON":       "key",
		"another type":   `{"type":"authorized_user","project_id":"goom-cafe","client_email":"a@b"}`,
		"no private key": `{"type":"service_account","project_id":"goom-cafe","client_email":"a@b","private_key":"none"}`,
	} {
		if _, err := NewFCM([]byte(file)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
