// Package buzzrelay is the buzz relay: it takes a buzz from a cafe's server
// and hands it to Google, which wakes the waiter's locked phone. The relay
// holds our Google project's key, so that no cafe's server needs it.
//
//	POST /v1/buzzes   a buzz for one phone, with the cafe's key
//	GET  /healthz     the relay is alive
//
// A cafe is known by its key, and the key works only from the cafe's
// server's addresses: a key that leaks is no use from anywhere else. The
// relay keeps only the keys' SHA-256.
//
// The answers to POST /v1/buzzes:
//
//	202  Google took it
//	400  the body is not a buzz
//	401  no key, or a key the relay does not know
//	403  a known key, from an address that is not its cafe's
//	410  Google says the token is no longer a phone's: the app must give a new one
//	502  Google refused it or did not answer
//
// The relay keeps nothing of a buzz, and never logs a token or a key: only
// the cafe's name and the answer.
package buzzrelay

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// Limits on a buzz, the same as the server's.
const (
	maxToken = 4096
	maxText  = 200
	maxBody  = 8 << 10
)

// ErrUnregistered is a token Google no longer knows: the app was removed,
// or gave a new token.
var ErrUnregistered = errors.New("the token is no longer a phone's")

// Sender hands a buzz to Google, or stands in for it.
type Sender interface {
	Send(ctx context.Context, token, text string) error
}

// Cafe is one cafe the relay serves.
type Cafe struct {
	// Name is how the log names it: "entoto".
	Name string `json:"name"`
	// KeySHA256 is the SHA-256 of the cafe's buzz key, in hex.
	KeySHA256 string `json:"key_sha256"`
	// From is the addresses its server sends from.
	From []netip.Prefix `json:"from"`
}

// Options are what a Relay needs.
type Options struct {
	Cafes  []Cafe
	Sender Sender
	Log    *slog.Logger
	// TrustedProxies are the addresses of a proxy in front of the relay,
	// believed when they name the client in X-Real-IP.
	TrustedProxies []netip.Prefix
}

// Relay serves the relay's routes.
type Relay struct {
	cafes   []cafe
	sender  Sender
	log     *slog.Logger
	proxies []netip.Prefix
	mux     *http.ServeMux
}

type cafe struct {
	name string
	key  []byte // the SHA-256
	from []netip.Prefix
}

// New returns the relay. Every cafe needs a name, a key's SHA-256 and at
// least one address.
func New(o Options) (*Relay, error) {
	if o.Sender == nil || o.Log == nil {
		return nil, errors.New("buzzrelay: a sender and a log are required")
	}
	r := &Relay{sender: o.Sender, log: o.Log, proxies: o.TrustedProxies, mux: http.NewServeMux()}
	for _, c := range o.Cafes {
		key, err := hex.DecodeString(c.KeySHA256)
		if c.Name == "" || err != nil || len(key) != sha256.Size || len(c.From) == 0 {
			return nil, fmt.Errorf("buzzrelay: the cafe %q needs a name, a key_sha256 of 64 hex digits and its addresses", c.Name)
		}
		r.cafes = append(r.cafes, cafe{name: c.Name, key: key, from: c.From})
	}
	r.mux.HandleFunc("POST /v1/buzzes", r.buzz)
	r.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = io.WriteString(w, "ok\n")
	})
	return r, nil
}

func (r *Relay) ServeHTTP(w http.ResponseWriter, req *http.Request) { r.mux.ServeHTTP(w, req) }

// KeySHA256 is the hex SHA-256 of a cafe's key, as Cafe.KeySHA256 holds it.
func KeySHA256(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:])
}

type buzz struct {
	Token string `json:"token"`
	Text  string `json:"text"`
}

func (r *Relay) buzz(w http.ResponseWriter, req *http.Request) {
	c, status := r.caller(req)
	if status != 0 {
		r.answer(w, req, "", status, "This server may not send buzzes.")
		return
	}
	var b buzz
	dec := json.NewDecoder(io.LimitReader(req.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&b); err != nil || b.Token == "" || len(b.Token) > maxToken || b.Text == "" || len(b.Text) > maxText {
		r.answer(w, req, c.name, http.StatusBadRequest, "A buzz is {\"token\", \"text\"}.")
		return
	}
	switch err := r.sender.Send(req.Context(), b.Token, b.Text); {
	case err == nil:
		r.answer(w, req, c.name, http.StatusAccepted, "")
	case errors.Is(err, ErrUnregistered):
		r.answer(w, req, c.name, http.StatusGone, "The token is no longer a phone's.")
	default:
		r.log.LogAttrs(req.Context(), slog.LevelError, "google refused a buzz",
			slog.String("cafe", c.name), slog.String("error", err.Error()))
		r.answer(w, req, c.name, http.StatusBadGateway, "Google did not take the buzz.")
	}
}

// caller is the cafe whose key the request carries, if the request comes
// from its server; otherwise the status that refuses it.
func (r *Relay) caller(req *http.Request) (cafe, int) {
	scheme, key, ok := strings.Cut(req.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || key == "" {
		return cafe{}, http.StatusUnauthorized
	}
	sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
	for _, c := range r.cafes {
		if subtle.ConstantTimeCompare(sum[:], c.key) != 1 {
			continue
		}
		from, ok := r.clientAddr(req)
		if !ok {
			return c, http.StatusForbidden
		}
		for _, p := range c.from {
			if p.Contains(from) {
				return c, 0
			}
		}
		return c, http.StatusForbidden
	}
	return cafe{}, http.StatusUnauthorized
}

// clientAddr is the address the request came from: the connection's, or,
// from a trusted proxy, the one it names.
func (r *Relay) clientAddr(req *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(req.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}, false
	}
	addr = addr.Unmap()
	for _, p := range r.proxies {
		if p.Contains(addr) {
			named, err := netip.ParseAddr(strings.TrimSpace(req.Header.Get("X-Real-IP")))
			return named.Unmap(), err == nil
		}
	}
	return addr, true
}

// answer writes the status, with a message for a refusal, and logs one
// line: the cafe and the status, never the token or the key.
func (r *Relay) answer(w http.ResponseWriter, req *http.Request, cafeName string, status int, message string) {
	r.log.LogAttrs(req.Context(), slog.LevelInfo, "buzz", slog.String("cafe", cafeName), slog.Int("status", status))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	body := map[string]string{}
	if message != "" {
		body["message"] = message
	}
	_ = json.NewEncoder(w).Encode(body)
}

// LogSender stands in for Google: it logs that a buzz would go, with a
// short fingerprint of the token so that two buzzes to one phone can be
// told apart. It sends nothing.
type LogSender struct {
	Log *slog.Logger
}

func (s LogSender) Send(ctx context.Context, token, text string) error {
	sum := sha256.Sum256([]byte(token))
	s.Log.LogAttrs(ctx, slog.LevelInfo, "a buzz, not sent: the stand-in sender",
		slog.String("phone", hex.EncodeToString(sum[:4])), slog.String("text", text))
	return nil
}
