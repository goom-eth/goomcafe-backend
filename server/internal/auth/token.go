package auth

import (
	"errors"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/clock"
)

const (
	// issuer is written into every token and required of every token.
	issuer = "goomcafe"
	// MinKeyLen is the shortest signing key accepted, in bytes.
	MinKeyLen = 32
	// A longer "token" is not one of ours; it is refused before any work.
	maxTokenLen = 1024
)

// errBadToken is the one answer for a token that is damaged, forged, expired
// or not ours. The caller learns nothing more, and neither does the log.
var errBadToken = errors.New("the token is not valid")

// tokenData is what a token says about its holder. It is a claim: the
// database is asked on every request whether it is still true.
type tokenData struct {
	StaffID  uuid.UUID
	Role     actor.Role
	BranchID uuid.UUID // uuid.Nil for the owner
	Version  int32
}

// claims is the token's body: a signed JSON object (a JWT, HS256).
type claims struct {
	Role   string `json:"role"`
	Branch string `json:"branch,omitempty"`
	Ver    int32  `json:"ver"`
	jwt.RegisteredClaims
}

type tokens struct {
	key    []byte
	ttl    time.Duration
	clock  clock.Clock
	parser *jwt.Parser
}

func newTokens(key []byte, ttl time.Duration, clk clock.Clock) *tokens {
	return &tokens{
		key:   key,
		ttl:   ttl,
		clock: clk,
		parser: jwt.NewParser(
			// Only our own way of signing. This is what refuses a token that
			// says "no signature", or one signed in another way.
			jwt.WithValidMethods([]string{jwt.SigningMethodHS256.Alg()}),
			jwt.WithIssuer(issuer),
			jwt.WithExpirationRequired(),
			jwt.WithIssuedAt(),
			jwt.WithStrictDecoding(),
			jwt.WithTimeFunc(clk.Now),
		),
	}
}

// issue makes a token for d, and says when it stops working.
func (t *tokens) issue(d tokenData) (token string, expiresAt time.Time, err error) {
	now := t.clock.Now().Truncate(time.Second)
	expiresAt = now.Add(t.ttl)
	c := claims{
		Role: string(d.Role),
		Ver:  d.Version,
		RegisteredClaims: jwt.RegisteredClaims{
			Issuer:    issuer,
			Subject:   d.StaffID.String(),
			IssuedAt:  jwt.NewNumericDate(now),
			ExpiresAt: jwt.NewNumericDate(expiresAt),
		},
	}
	if d.BranchID != uuid.Nil {
		c.Branch = d.BranchID.String()
	}
	token, err = jwt.NewWithClaims(jwt.SigningMethodHS256, c).SignedString(t.key)
	return token, expiresAt, err
}

// parse checks the signature and the dates of a token and returns what it
// says. Every failure is errBadToken.
func (t *tokens) parse(raw string) (tokenData, error) {
	if raw == "" || len(raw) > maxTokenLen {
		return tokenData{}, errBadToken
	}
	var c claims
	_, err := t.parser.ParseWithClaims(raw, &c, func(*jwt.Token) (any, error) { return t.key, nil })
	if err != nil {
		return tokenData{}, errBadToken
	}

	d := tokenData{Role: actor.Role(c.Role), Version: c.Ver}
	if !d.Role.Valid() || d.Version < 1 {
		return tokenData{}, errBadToken
	}
	if d.StaffID, err = uuid.Parse(c.Subject); err != nil || d.StaffID == uuid.Nil {
		return tokenData{}, errBadToken
	}
	if c.Branch != "" {
		if d.BranchID, err = uuid.Parse(c.Branch); err != nil {
			return tokenData{}, errBadToken
		}
	}
	// The owner has no branch; everyone else has one. A token that says
	// otherwise was not made here.
	if (d.Role == actor.RoleOwner) != (d.BranchID == uuid.Nil) {
		return tokenData{}, errBadToken
	}
	return d, nil
}
