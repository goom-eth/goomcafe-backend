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
//
// A waiter logs in only from a phone that joined (package devices): the app
// sends the phone's secret with the code and the PIN, and the token belongs
// to that phone. Once the phone is removed, every request with that token
// answers device_removed, at once. A manager and the owner need no phone; a
// phone's secret sent with a manager's login is not used.
//
// Wrong logins are slowed down, per login and per address: after a few,
// every further try must wait, longer each time (perLogin, perAddress).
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
	"goomcafe.et/server/internal/platform/ratelimit"
)

// The error codes of this package, as the API contract lists them.
const (
	// CodeInvalidCredentials is the one answer to a login that fails,
	// whatever the reason.
	CodeInvalidCredentials apierr.Code = "invalid_credentials"
	// CodeDeviceRemoved answers a waiter's phone that was removed, or whose
	// secret is not known. The app then shows the joining screen.
	CodeDeviceRemoved apierr.Code = "device_removed"
	// CodeApprovalInvalid answers a manager's code and PIN, typed on a
	// waiter's screen, that do not approve: wrong, or not a manager of the
	// branch, whatever the reason.
	CodeApprovalInvalid apierr.Code = "approval_invalid"
)

// The limits on wrong logins (the contract: "Wrong logins are limited"). A
// person who mistypes a few times never waits; a guesser soon waits a
// quarter of an hour between tries. An address gets more free tries than a
// login, because the people of a cafe may share one.
var (
	perLogin   = ratelimit.Rule{Free: 5, First: time.Second, Max: 15 * time.Minute, Forget: time.Hour}
	perAddress = ratelimit.Rule{Free: 20, First: time.Second, Max: 15 * time.Minute, Forget: time.Hour}
)

// maxPhoneSecret is the longest device_secret the contract allows.
const maxPhoneSecret = 128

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
	// Proxies are where Caddy is, to know a login's address.
	Proxies ratelimit.Proxies
}

// Service logs people in and checks every request's token.
type Service struct {
	db      *db.DB
	q       *authdb.Queries
	tokens  *tokens
	audit   *audit.Log
	clock   clock.Clock
	proxies ratelimit.Proxies

	// Wrong logins, per login and per address.
	wrongPerLogin, wrongPerAddress *ratelimit.Backoff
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
		db:              database,
		q:               authdb.New(database),
		tokens:          newTokens(opts.Key, opts.TokenTTL, opts.Clock),
		audit:           opts.Audit,
		clock:           opts.Clock,
		proxies:         opts.Proxies,
		wrongPerLogin:   ratelimit.NewBackoff(opts.Clock, perLogin),
		wrongPerAddress: ratelimit.NewBackoff(opts.Clock, perAddress),
	}
}

// Register adds the login routes, "who am I?", and the owner's own.
func (s *Service) Register(api *access.Router) {
	api.Post(access.Public, "/auth/login/owner", s.loginOwner)
	api.Post(access.Public, "/auth/login/staff", s.loginStaff)
	api.Post(access.Public, "/auth/logout", s.logout)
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

// LoginResponse matches the LoginResponse schema in the contract. Token is
// nil when the login is kept in a cookie.
type LoginResponse struct {
	Token     *string   `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
	Me        Me        `json:"me"`
}

type ownerLoginRequest struct {
	Phone    string `json:"phone"`
	Password string `json:"password"`
	Cookie   bool   `json:"cookie"`
}

type staffLoginRequest struct {
	Code         string `json:"code"`
	PIN          string `json:"pin"`
	DeviceSecret string `json:"device_secret"`
	Cookie       bool   `json:"cookie"`
}

// attempt is one try at logging in.
type attempt struct {
	// owner says which door was used: the owner's door lets only the owner
	// in, the staff door only managers and waiters.
	owner bool
	// login is the owner's phone number, or a manager's or a waiter's code.
	login string
	// secret is the password or the PIN.
	secret string
	// phone is a waiter's phone's secret; "" from the staff pages.
	phone string
	// cookie keeps the login in a cookie, for the staff pages.
	cookie bool
}

// key is what the wrong tries of a login are counted under. Capital and
// small letters are the same code.
func (a attempt) key() string {
	if a.owner {
		return "owner:" + a.login
	}
	return "staff:" + strings.ToLower(a.login)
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
	return s.login(w, r, attempt{owner: true, login: login, secret: req.Password, cookie: req.Cookie})
}

func (s *Service) loginStaff(w http.ResponseWriter, r *http.Request) error {
	var req staffLoginRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	if err := required(field{"code", req.Code}, field{"pin", req.PIN}); err != nil {
		return err
	}
	if len(req.DeviceSecret) > maxPhoneSecret {
		return apierr.Validation(apierr.Field{Field: "device_secret", Code: "too_long", Message: "This is not a phone's secret."})
	}
	return s.login(w, r, attempt{login: strings.TrimSpace(req.Code), secret: req.PIN, phone: req.DeviceSecret, cookie: req.Cookie})
}

// login is both logins.
//
// Every failure looks the same and takes the same time: an unknown login, a
// wrong secret, a person who is switched off, the wrong door, a waiter with
// no phone. Each one counts against the login and the address. Only a
// waiter whose code and PIN are right learns that their phone is not joined.
func (s *Service) login(w http.ResponseWriter, r *http.Request, a attempt) error {
	ctx := r.Context()
	row, ok, err := s.try(r, a, func(row authdb.GetStaffByLoginRow) bool {
		role := actor.Role(row.Role)
		return role.Valid() && (role == actor.RoleOwner) == a.owner && (role != actor.RoleWaiter || a.phone != "")
	})
	if err != nil {
		return err
	}
	role := actor.Role(row.Role)
	if !ok {
		return apierr.New(http.StatusBadRequest, CodeInvalidCredentials, "The login or the password is wrong.")
	}

	d := tokenData{StaffID: row.ID, Role: role, Version: row.TokenVersion}
	if row.BranchID != nil {
		d.BranchID = *row.BranchID
	}
	if role == actor.RoleWaiter {
		now := s.clock.Now()
		device, err := s.q.SeePhone(ctx, authdb.SeePhoneParams{SeenAt: &now, SecretHash: passhash.SHA256(a.phone), StaffID: row.ID})
		if db.IsNoRows(err) {
			return deviceRemoved()
		}
		if err != nil {
			return err
		}
		d.Device = device
	}
	token, expiresAt, err := s.tokens.issue(d)
	if err != nil {
		return err
	}
	logCaller(ctx, d.actor())
	return httpx.JSON(w, http.StatusOK, LoginResponse{
		Token:     s.hand(w, token, expiresAt, a.cookie),
		ExpiresAt: expiresAt,
		Me:        Me{ID: row.ID, Name: row.Name, Role: role, BranchID: row.BranchID},
	})
}

// Approve checks a manager's code and PIN, typed on a waiter's phone to
// approve something there, such as a discount, and returns the manager. Only
// an active manager of the branch approves. It is limited like a login, and
// counts with the logins of the same code, so that it is no way around
// their limit; every failure answers 403 approval_invalid.
func (s *Service) Approve(r *http.Request, branch uuid.UUID, code, pin string) (uuid.UUID, error) {
	row, ok, err := s.try(r, attempt{login: strings.TrimSpace(code), secret: pin}, func(row authdb.GetStaffByLoginRow) bool {
		return actor.Role(row.Role) == actor.RoleManager && row.BranchID != nil && *row.BranchID == branch
	})
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, apierr.New(http.StatusForbidden, CodeApprovalInvalid, "This code and PIN do not approve it: they are not a manager's of this branch.")
	}
	return row.ID, nil
}

// try checks a login and its secret, for a person whom allowed lets in; a
// person who is switched off never is. A wrong try counts against the login
// and the address, and a right one forgets the login's wrong tries. Every
// wrong try takes the time of a right one.
func (s *Service) try(r *http.Request, a attempt, allowed func(authdb.GetStaffByLoginRow) bool) (authdb.GetStaffByLoginRow, bool, error) {
	var row authdb.GetStaffByLoginRow
	if wait := max(s.wrongPerLogin.Wait(a.key()), s.wrongPerAddress.Wait(s.proxies.Addr(r))); wait > 0 {
		return row, false, apierr.RateLimited(wait)
	}
	found := false
	if a.login != "" {
		var err error
		row, err = s.q.GetStaffByLogin(r.Context(), a.login)
		switch {
		case err == nil:
			found = true
		case !db.IsNoRows(err):
			return row, false, err
		}
	}
	var ok bool
	if found && row.Active && allowed(row) {
		ok = passhash.Matches(row.SecretHash, a.secret)
	} else {
		ok = passhash.Decoy(a.secret)
	}
	if !ok {
		s.wrongPerLogin.Fail(a.key())
		s.wrongPerAddress.Fail(s.proxies.Addr(r))
		return row, false, nil
	}
	s.wrongPerLogin.Reset(a.key())
	return row, true, nil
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

// Guard is the middleware that lets a person's request through when they
// pass the level.
//
//   - public: everyone passes, and no token is read.
//   - staff, manager, owner: the request needs a token that still holds.
//     Without one the answer is 401 signed_out; with one of too low a role
//     it is 403 forbidden.
//
// The guest level is a guest's phone, not a person: package service guards
// it. Asking this guard for it stops the server at start.
func (s *Service) Guard(level access.Level) httpx.Middleware {
	switch level {
	case access.Public:
		return func(next http.Handler) http.Handler { return next }
	case access.Staff, access.Manager, access.Owner:
	default:
		panic("auth: the level " + level.String() + " is not a person's")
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
	raw, ok, byCookie := loginToken(r)
	if !ok {
		return actor.Actor{}, unauthorized("Log in first.")
	}
	if byCookie && httpx.CrossSite(r) {
		return actor.Actor{}, apierr.Forbidden("Another site may not use this login.")
	}
	d, err := s.tokens.parse(raw)
	if err != nil {
		return actor.Actor{}, unauthorized("The login is no longer valid.")
	}

	var device *uuid.UUID
	if d.Device != uuid.Nil {
		device = &d.Device
	}
	row, err := s.q.GetCaller(r.Context(), authdb.GetCallerParams{ID: d.StaffID, DeviceID: device})
	if db.IsNoRows(err) {
		return actor.Actor{}, unauthorized("The login is no longer valid.")
	}
	if err != nil {
		return actor.Actor{}, err
	}
	// A removed phone is signed out whatever else the token says.
	if device != nil && !row.PhoneJoined {
		return actor.Actor{}, unauthorized("This phone was removed.")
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
	return actor.Actor{StaffID: d.StaffID, Role: d.Role, BranchID: d.BranchID, DeviceID: d.Device}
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
	return apierr.SignedOut(message).WithHeader("WWW-Authenticate", "Bearer")
}

// deviceRemoved refuses a login from a phone that was removed, or that never
// joined. Once logged in, a removed phone is signed out like any other
// login that ended.
func deviceRemoved() error {
	return apierr.New(http.StatusBadRequest, CodeDeviceRemoved, "This phone is not joined. Join it again with a code from the manager.")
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
