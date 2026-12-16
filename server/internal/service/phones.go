package service

import (
	"context"
	"crypto/rand"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/service/servicedb"
)

// A guest's phone carries its code in a cookie that the page's scripts
// cannot read and that other sites cannot send. It is sent with the guest
// routes only, and lasts a day from the last time the phone opened a
// sticker.
const (
	phoneCookie     = "goomcafe_guest"
	phoneCookiePath = "/api/v1/guest"
	codeLasts       = 24 * time.Hour
)

// How long a guest's phone sees a visit (the website's handoff of 16
// December 2026, A1): while it is open, with no limit; once it is closed,
// two hours more; an open visit nothing happened in for six hours is over
// for guests, and the next phone starts in none. A phone with an old photo
// of the sticker must never read another party's orders.
const (
	closedShown = 2 * time.Hour
	idleEnds    = 6 * time.Hour
)

// join attaches a phone to the table of a sticker, and to the visit open
// there now (point 15). A phone that has a code keeps it; another gets a new
// one.
func (s *Service) join(w http.ResponseWriter, r *http.Request) error {
	if httpx.CrossSite(r) {
		return apierr.Forbidden("Another site may not open a table.")
	}
	ctx := r.Context()
	sticker := r.PathValue("sticker_code")
	now := s.now()
	code := ""
	if c, err := r.Cookie(phoneCookie); err == nil {
		code = c.Value
	}

	var phone uuid.UUID
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := servicedb.New(tx)
		table, err := q.TableBySticker(ctx, sticker)
		if db.IsNoRows(err) {
			return apierr.NotFound("This sticker opens no table.")
		}
		if err != nil {
			return err
		}
		visit, err := liveVisitID(ctx, q, table.ID, now)
		if err != nil {
			return err
		}
		if code != "" {
			phone, err = q.ReattachPhone(ctx, servicedb.ReattachPhoneParams{
				BranchID: table.BranchID, TableID: table.ID, StickerCode: sticker, VisitID: visit,
				Now: now, CodeHash: passhash.SHA256(code), Since: now.Add(-codeLasts),
			})
			if err == nil {
				return nil
			}
			if !db.IsNoRows(err) {
				return err
			}
		}
		code = rand.Text()
		phone, err = q.AddPhone(ctx, servicedb.AddPhoneParams{
			CodeHash: passhash.SHA256(code), BranchID: table.BranchID, TableID: table.ID,
			StickerCode: sticker, VisitID: visit, Now: now,
		})
		return err
	})
	if err != nil {
		return err
	}

	view, err := readPhone(ctx, servicedb.New(s.db), phone, now)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: phoneCookie, Value: code, Path: phoneCookiePath, MaxAge: int(codeLasts / time.Second),
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	return httpx.JSON(w, http.StatusOK, view)
}

// phoneVisit is the visit a phone acts in: its own, which must be open, or
// the table's open one, which the phone joins; nil when the table has none.
// A phone whose visit is over opens the sticker again.
func phoneVisit(ctx context.Context, q *servicedb.Queries, g actor.Guest, now time.Time) (*servicedb.TableVisit, error) {
	phone, err := q.GetPhone(ctx, g.PhoneID)
	if err != nil {
		return nil, err
	}
	if phone.VisitID != nil {
		v, err := q.GetVisit(ctx, *phone.VisitID)
		if err != nil {
			return nil, err
		}
		if !isOpen(v.State) {
			return nil, visitNotOpen()
		}
		return &v, nil
	}
	v, err := q.LiveOpenVisit(ctx, servicedb.LiveOpenVisitParams{TableID: g.TableID, IdleBefore: now.Add(-idleEnds)})
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	err = q.AttachPhoneToVisit(ctx, servicedb.AttachPhoneToVisitParams{VisitID: v.ID, ID: g.PhoneID, TableID: g.TableID})
	return &v, err
}

// liveVisitID is the table's open visit a phone may join, or nil when it
// has none (or only one that is over for guests).
func liveVisitID(ctx context.Context, q *servicedb.Queries, table uuid.UUID, now time.Time) (*uuid.UUID, error) {
	v, err := q.LiveOpenVisit(ctx, servicedb.LiveOpenVisitParams{TableID: table, IdleBefore: now.Add(-idleEnds)})
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &v.ID, nil
}

// Guard is the middleware of the guest level: the phone's code must hold.
// It puts the phone into the request's context.
func (s *Service) Guard() httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return httpx.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
			g, err := s.phone(r)
			if err != nil {
				return err
			}
			ctx := r.Context()
			httpx.AddLogAttrs(ctx, slog.String("guest_phone_id", g.PhoneID.String()), slog.String("branch_id", g.BranchID.String()))
			next.ServeHTTP(w, r.WithContext(actor.WithGuest(ctx, g)))
			return nil
		})
	}
}

// phone reads the phone of the request's code. The code holds for a day
// after the phone last opened a sticker, and while that table still has the
// same sticker: a sticker that is replaced cuts its phones off.
func (s *Service) phone(r *http.Request) (actor.Guest, error) {
	if httpx.CrossSite(r) {
		return actor.Guest{}, apierr.Forbidden("Another site may not use this phone's code.")
	}
	c, err := r.Cookie(phoneCookie)
	if err != nil || c.Value == "" {
		return actor.Guest{}, apierr.SignedOut("Open the table's sticker first.")
	}
	row, err := servicedb.New(s.db).PhoneByCode(r.Context(), servicedb.PhoneByCodeParams{
		CodeHash: passhash.SHA256(c.Value), Since: s.now().Add(-codeLasts),
	})
	if db.IsNoRows(err) {
		return actor.Guest{}, apierr.SignedOut("This phone's code has ended. Open the table's sticker again.")
	}
	if err != nil {
		return actor.Guest{}, err
	}
	// A visit the phone may no longer see is let go here, before anything
	// reads it: the visit, the bill and the rating then answer as for a
	// phone in no visit.
	now := s.now()
	_, err = servicedb.New(s.db).EndPhoneVisit(r.Context(), servicedb.EndPhoneVisitParams{
		ID: row.ID, ClosedBefore: now.Add(-closedShown), IdleBefore: now.Add(-idleEnds),
	})
	if err != nil {
		return actor.Guest{}, err
	}
	return actor.Guest{PhoneID: row.ID, BranchID: row.BranchID, TableID: row.TableID}, nil
}

// guestVisit answers what the phone shows.
func (s *Service) guestVisit(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	g := actor.MustGuest(ctx)
	var view GuestVisit
	err := s.db.InSnapshot(ctx, func(tx db.Tx) error {
		var err error
		view, err = readPhone(ctx, servicedb.New(tx), g.PhoneID, s.now())
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, view)
}

// guestLine is the phone's open line. Every 20 seconds it checks that the
// phone's code still holds.
func (s *Service) guestLine(w http.ResponseWriter, r *http.Request) error {
	g := actor.MustGuest(r.Context())
	viewer := events.Viewer{GuestID: g.PhoneID, BranchID: g.BranchID}
	return s.hub.Serve(w, r, viewer, func(r *http.Request) error {
		_, err := s.phone(r)
		return err
	})
}
