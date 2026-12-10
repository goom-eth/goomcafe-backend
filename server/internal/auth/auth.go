// Package auth is logging in, and knowing who calls.
//
// Two logins (technical design, section 10):
//
//   - the owner, with a phone number and a password;
//   - a manager or a waiter, with a code and a PIN.
//
// Both answer with a token. The token names the caller; the database
// decides: on every request Guard loads the person and refuses the token
// when they are switched off, or when their role, their branch or their
// token version is no longer what the token says. Switching someone off,
// moving them or resetting their PIN therefore takes effect on their very
// next request.
package auth

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/auth/authdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/platform/phone"
)

// CodeInvalidCredentials is the one answer to a login that fails, whatever
// the reason. It is in the API contract.
const CodeInvalidCredentials apierr.Code = "invalid_credentials"

// Options configures the Service.
type Options struct {
	// Key signs the tokens. At least MinKeyLen bytes; config checks it.
	Key []byte
	// TokenTTL is how long a token works by itself.
	TokenTTL time.Duration
	// Clock tells the time. Nil means the real clock.
	Clock clock.Clock
	// Audit writes the audit entries of the owner's own changes. Nil means
	// a log on Clock.
	Audit *audit.Log
}

// Service logs people in and checks every request's token.
type Service struct {
	db     *db.DB
	q      *authdb.Queries
	tokens *tokens
	audit  *audit.Log
}

// New returns the Service. It panics on options that config would have
// refused: that is a mistake in the program, not something to handle.
func New(database *db.DB, opts Options) *Service {
	if len(opts.Key) < MinKeyLen {
		panic("auth.New: the signing key is too short")
	}
	if opts.TokenTTL <= 0 {
		panic("auth.New: the token lifetime must be positive")
	}
	if opts.Clock == nil {
		opts.Clock = clock.System()
	}
	if opts.Audit == nil {
		opts.Audit = audit.New(opts.Clock)
	}
	// Prepare the decoy now, so that the first failed login after a start
	// takes as long as every later one.
	go passhash.Decoy("")
	return &Service{
		db:     database,
		q:      authdb.New(database),
		tokens: newTokens(opts.Key, opts.TokenTTL, opts.Clock),
		audit:  opts.Audit,
	}
}

// Register adds the login routes, "who am I?", and the owner's own.
func (s *Service) Register(api *access.Router) {
	api.Post(access.Public, "/auth/login/owner", s.loginOwner)
	api.Post(access.Public, "/auth/login/staff", s.loginStaff)
	api.Get(access.Staff, "/me", s.me)

	api.Put(access.Owner, "/me/password", s.changePassword)
	api.Get(access.Owner, "/me/settings", s.getSettings)
	api.Patch(access.Owner, "/me/settings", s.updateSettings)
}

// --- Logging in -------------------------------------------------------------

// Me is the caller, as the API shows them. It matches the Me schema in
// contract/openapi.yaml.
type Me struct {
	ID       uuid.UUID  `json:"id"`
	Name     string     `json:"name"`
	Role     actor.Role `json:"role"`
	BranchID *uuid.UUID `json:"branch_id"`
}

// LoginResponse matches the LoginResponse schema in the contract.
type LoginResponse struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	Me        Me        `json:"me"`
}

type ownerLoginRequest struct {
	Phone    string `json:"phone"`
	Password string `json:"password"`
}

type staffLoginRequest struct {
	Code string `json:"code"`
	PIN  string `json:"pin"`
}

func (s *Service) loginOwner(w http.ResponseWriter, r *http.Request) error {
	var req ownerLoginRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := required(field{"phone", req.Phone}, field{"password", req.Password}); err != nil {
		return err
	}
	// A number that cannot be a phone number is simply a wrong login.
	login, _ := phone.Normalize(req.Phone)
	return s.login(w, r, login, req.Password, true)
}

func (s *Service) loginStaff(w http.ResponseWriter, r *http.Request) error {
	var req staffLoginRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := required(field{"code", req.Code}, field{"pin", req.PIN}); err != nil {
		return err
	}
	return s.login(w, r, strings.TrimSpace(req.Code), req.PIN, false)
}

// login is both logins. owner says which door was used: the owner's door
// lets only the owner in, the staff door only managers and waiters.
//
// Every failure looks the same and takes the same time: an unknown login, a
// wrong secret, a person who is switched off, the wrong door.
func (s *Service) login(w http.ResponseWriter, r *http.Request, login, secret string, owner bool) error {
	ctx := r.Context()

	var row authdb.GetStaffByLoginRow
	found := false
	if login != "" {
		var err error
		row, err = s.q.GetStaffByLogin(ctx, login)
		switch {
		case err == nil:
			found = true
		case !db.IsNoRows(err):
			return err
		}
	}
	role := actor.Role(row.Role)
	allowed := found && row.Active && role.Valid() && (role == actor.RoleOwner) == owner

	var ok bool
	if allowed {
		ok = passhash.Matches(row.SecretHash, secret)
	} else {
		ok = passhash.Decoy(secret)
	}
	if !ok {
		return apierr.New(http.StatusUnauthorized, CodeInvalidCredentials, "The login or the password is wrong.")
	}

	d := tokenData{StaffID: row.ID, Role: role, Version: row.TokenVersion}
	if row.BranchID != nil {
		d.BranchID = *row.BranchID
	}
	token, expiresAt, err := s.tokens.issue(d)
	if err != nil {
		return err
	}
	logCaller(ctx, d.actor())
	return httpx.JSON(w, http.StatusOK, LoginResponse{
		Token:     token,
		ExpiresAt: expiresAt,
		Me:        Me{ID: row.ID, Name: row.Name, Role: role, BranchID: row.BranchID},
	})
}

// me answers "who am I?": the caller, as the database has them now. A
// screen calls it when it starts, to learn the role and the branch.
func (s *Service) me(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	// The guard has just checked this person. The name is read here, and
	// not carried from the guard, because the context holds IDs only.
	row, err := s.q.GetStaffByID(ctx, actor.Must(ctx).StaffID)
	if db.IsNoRows(err) {
		return unauthorized("The login is no longer valid.")
	}
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, Me{ID: row.ID, Name: row.Name, Role: actor.Role(row.Role), BranchID: row.BranchID})
}

type field struct{ name, value string }

// required answers validation_failed with every empty field at once.
func required(fields ...field) error {
	var missing []apierr.Field
	for _, f := range fields {
		if strings.TrimSpace(f.value) == "" {
			missing = append(missing, apierr.Field{Field: f.name, Code: "required", Message: "This field is required."})
		}
	}
	if len(missing) > 0 {
		return apierr.Validation(missing...)
	}
	return nil
}

// --- Every other request ----------------------------------------------------

// Guard is the access.Guard of the server: the middleware that lets a
// request through when its caller passes the level.
//
//   - public: everyone passes, and no token is read.
//   - staff, manager, owner: the request needs a token that still holds.
//     Without one the answer is 401 unauthorized; with one of too low a role
//     it is 403 forbidden.
//   - guest: built in phase B3. A route that asks for it today stops the
//     server at start, not a guest at night.
func (s *Service) Guard(level access.Level) httpx.Middleware {
	switch level {
	case access.Public:
		return func(next http.Handler) http.Handler { return next }
	case access.Staff, access.Manager, access.Owner:
	default:
		panic("auth: the level " + level.String() + " is not built yet")
	}
	return func(next http.Handler) http.Handler {
		return httpx.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			a, err := s.authenticate(r)
			if err != nil {
				return err
			}
			ctx := r.Context()
			logCaller(ctx, a)
			if !access.Allows(level, a.Role) {
				return apierr.Forbidden("Your role may not do this.")
			}
			next.ServeHTTP(w, r.WithContext(actor.With(ctx, a)))
			return nil
		})
	}
}

// authenticate reads the token and asks the database whether it still holds.
func (s *Service) authenticate(r *http.Request) (actor.Actor, error) {
	raw, ok := bearer(r.Header.Get("Authorization"))
	if !ok {
		return actor.Actor{}, unauthorized("Log in first.")
	}
	d, err := s.tokens.parse(raw)
	if err != nil {
		return actor.Actor{}, unauthorized("The login is no longer valid.")
	}

	row, err := s.q.GetStaffByID(r.Context(), d.StaffID)
	if db.IsNoRows(err) {
		return actor.Actor{}, unauthorized("The login is no longer valid.")
	}
	if err != nil {
		return actor.Actor{}, err
	}
	var branch uuid.UUID
	if row.BranchID != nil {
		branch = *row.BranchID
	}
	// Switched off, moved to another branch, given another role, or given a
	// new PIN since the token was made: the token no longer describes them.
	if !row.Active || actor.Role(row.Role) != d.Role || branch != d.BranchID || row.TokenVersion != d.Version {
		return actor.Actor{}, unauthorized("The login is no longer valid.")
	}
	return d.actor(), nil
}

func (d tokenData) actor() actor.Actor {
	return actor.Actor{StaffID: d.StaffID, Role: d.Role, BranchID: d.BranchID}
}

// bearer returns the token of an "Authorization: Bearer <token>" header.
func bearer(header string) (string, bool) {
	scheme, token, found := strings.Cut(header, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

func unauthorized(message string) error {
	return apierr.Unauthorized(message).WithHeader("WWW-Authenticate", "Bearer")
}

// logCaller adds who called to the request's access log line. IDs only.
func logCaller(ctx context.Context, a actor.Actor) {
	attrs := []slog.Attr{
		slog.String("staff_id", a.StaffID.String()),
		slog.String("role", string(a.Role)),
	}
	if a.BranchID != uuid.Nil {
		attrs = append(attrs, slog.String("branch_id", a.BranchID.String()))
	}
	httpx.AddLogAttrs(ctx, attrs...)
}
