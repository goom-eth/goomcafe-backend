// Package ratings is the guests' ratings (GOO-55): stars for their visit,
// and a thumb up or down for each dish of their own order, once the visit
// is settled; and, for the manager, each waiter's stars and each dish's
// thumbs.
//
//	GET  /api/v1/guest/rating                 guest    what the phone gave, and whether it may rate
//	POST /api/v1/guest/rating/stars           guest    1 to 5 stars, once per phone that ordered (point 21)
//	POST /api/v1/guest/rating/dishes          guest    a thumb for a dish of its own order, once
//	GET  /api/v1/branches/{branch_id}/ratings manager  the stars of each waiter, the thumbs of each dish
//
// Only a phone that sent an order the waiter confirmed at the visit gives
// it stars (GOO-171): a photo of the table's sticker lets anyone open it,
// but not order without the waiter, so one person with many phones cannot
// give a waiter many stars. A guest who ordered through a friend's phone,
// or by telling the waiter, gives none.
//
// The stars go to the person who settled the visit, as live service
// recorded it (table_visits.closed_by): for tables that paid together, the
// one who settled the group. Everything is optional, and a rating is
// never changed. The database decides "once": a second rating of the same
// thing is refused by its unique constraint, however close the two came.
package ratings

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/ratings/ratingsdb"
)

// The error codes of ratings, as the contract names them.
const (
	CodeVisitNotOpen    apierr.Code = "visit_not_open"
	CodeVisitNotSettled apierr.Code = "visit_not_settled"
	CodeAlreadyRated    apierr.Code = "already_rated"
	CodeDidNotOrder     apierr.Code = "did_not_order"
)

// The thumbs.
const (
	ThumbUp   = "up"
	ThumbDown = "down"
)

// Ratings answers the ratings' routes.
type Ratings struct {
	db    *db.DB
	clock clock.Clock
}

// New returns the ratings, which tell the time by c.
func New(database *db.DB, c clock.Clock) *Ratings {
	return &Ratings{db: database, clock: c}
}

// Register adds the routes.
func (rt *Ratings) Register(api *access.Router) {
	api.Get(access.Guest, "/guest/rating", rt.guestRating)
	api.Post(access.Guest, "/guest/rating/stars", rt.giveStars)
	api.Post(access.Guest, "/guest/rating/dishes", rt.giveThumb)
	api.Get(access.Manager, "/branches/{branch_id}/ratings", rt.branchRatings)
}

// now is the clock's time, as the database keeps it: to the microsecond.
func (rt *Ratings) now() time.Time { return rt.clock.Now().Truncate(time.Microsecond) }

// GuestRating matches the GuestRating schema.
type GuestRating struct {
	CanRate bool        `json:"can_rate"`
	Stars   *int32      `json:"stars"`
	Dishes  []DishThumb `json:"dishes"`
}

// DishThumb matches the DishThumb schema.
type DishThumb struct {
	OrderItemID uuid.UUID `json:"order_item_id"`
	Thumb       string    `json:"thumb"`
}

// BranchRatings matches the BranchRatings schema.
type BranchRatings struct {
	Waiters []WaiterStars `json:"waiters"`
	Dishes  []DishRatings `json:"dishes"`
}

// WaiterStars matches the WaiterStars schema.
type WaiterStars struct {
	StaffID      uuid.UUID `json:"staff_id"`
	Name         string    `json:"name"`
	Ratings      int32     `json:"ratings"`
	StarsAverage float64   `json:"stars_average"`
}

// DishRatings matches the DishRatings schema.
type DishRatings struct {
	ItemID uuid.UUID `json:"item_id"`
	Name   string    `json:"name"`
	NameAm *string   `json:"name_am"`
	Up     int32     `json:"up"`
	Down   int32     `json:"down"`
}

// phoneVisit is the visit a guest's phone sees.
type phoneVisit struct {
	id, branch uuid.UUID
	// settled: paid, so it may be rated. A visit closed unpaid is not.
	settled bool
	// settledBy is who settled it, when that is known.
	settledBy *uuid.UUID
	// ordered: the phone sent an order at it that the waiter confirmed, so
	// it may give stars.
	ordered bool
}

// visitOf is the visit the phone sees, or visit_not_open when it sees none.
func visitOf(ctx context.Context, q *ratingsdb.Queries, phone uuid.UUID) (phoneVisit, error) {
	row, err := q.PhoneVisit(ctx, phone)
	if err != nil {
		return phoneVisit{}, err
	}
	if row.VisitID == nil {
		return phoneVisit{}, apierr.Conflict(CodeVisitNotOpen, "The table has no visit yet: there is nothing to rate.")
	}
	ordered, err := q.PhoneOrdered(ctx, ratingsdb.PhoneOrderedParams{VisitID: *row.VisitID, PhoneID: phone})
	if err != nil {
		return phoneVisit{}, err
	}
	return phoneVisit{id: *row.VisitID, branch: *row.BranchID, settled: *row.State == "settled", settledBy: row.ClosedBy, ordered: ordered}, nil
}

// mayRate refuses a visit that is not settled.
func (v phoneVisit) mayRate() error {
	if !v.settled {
		return apierr.Conflict(CodeVisitNotSettled, "The visit is rated once it is paid.")
	}
	return nil
}

// ratingOf is what the phone gave for its visit.
func ratingOf(ctx context.Context, q *ratingsdb.Queries, v phoneVisit, phone uuid.UUID) (GuestRating, error) {
	out := GuestRating{CanRate: v.settled && v.ordered, Dishes: []DishThumb{}}
	stars, err := q.PhoneStars(ctx, ratingsdb.PhoneStarsParams{VisitID: v.id, PhoneID: phone})
	switch {
	case err == nil:
		out.Stars = &stars
	case !db.IsNoRows(err):
		return GuestRating{}, err
	}
	thumbs, err := q.PhoneThumbs(ctx, ratingsdb.PhoneThumbsParams{VisitID: v.id, PhoneID: phone})
	if err != nil {
		return GuestRating{}, err
	}
	for _, t := range thumbs {
		out.Dishes = append(out.Dishes, DishThumb{OrderItemID: t.OrderItemID, Thumb: t.Thumb})
	}
	return out, nil
}

// guestRating is GET /guest/rating.
func (rt *Ratings) guestRating(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	phone := actor.MustGuest(ctx).PhoneID
	var out GuestRating
	err := rt.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := ratingsdb.New(tx)
		v, err := visitOf(ctx, q, phone)
		if err != nil {
			return err
		}
		out, err = ratingOf(ctx, q, v, phone)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

type starsRequest struct {
	Stars *int64 `json:"stars"`
}

// giveStars is POST /guest/rating/stars.
func (rt *Ratings) giveStars(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req starsRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var f valid.Fields
	if req.Stars == nil {
		f.Add("stars", "required", "This field is required.")
	} else {
		f.Range("stars", *req.Stars, 1, 5)
	}
	if err := f.Err(); err != nil {
		return err
	}
	phone := actor.MustGuest(ctx).PhoneID
	var out GuestRating
	err := rt.db.InTx(ctx, func(tx db.Tx) error {
		q := ratingsdb.New(tx)
		v, err := visitOf(ctx, q, phone)
		if err != nil {
			return err
		}
		if err := v.mayRate(); err != nil {
			return err
		}
		if !v.ordered {
			return apierr.Conflict(CodeDidNotOrder, "Only a phone that sent an order at this visit gives it stars.")
		}
		err = q.AddStars(ctx, ratingsdb.AddStarsParams{
			BranchID: v.branch, VisitID: v.id, PhoneID: phone, WaiterID: v.settledBy,
			Stars: int32(*req.Stars), RatedAt: rt.now(),
		})
		if db.IsUnique(err, "ratings_once") {
			return apierr.Conflict(CodeAlreadyRated, "This phone already gave its stars.")
		}
		if err != nil {
			return err
		}
		out, err = ratingOf(ctx, q, v, phone)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

type thumbRequest struct {
	OrderItemID string `json:"order_item_id"`
	Thumb       string `json:"thumb"`
}

// giveThumb is POST /guest/rating/dishes.
func (rt *Ratings) giveThumb(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var req thumbRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var f valid.Fields
	item := f.ID("order_item_id", req.OrderItemID, "a dish of your order")
	switch req.Thumb {
	case ThumbUp, ThumbDown:
	case "":
		f.Add("thumb", "required", "This field is required.")
	default:
		f.Add("thumb", "invalid", "Must be up or down.")
	}
	if err := f.Err(); err != nil {
		return err
	}
	phone := actor.MustGuest(ctx).PhoneID
	var out GuestRating
	err := rt.db.InTx(ctx, func(tx db.Tx) error {
		q := ratingsdb.New(tx)
		v, err := visitOf(ctx, q, phone)
		if err != nil {
			return err
		}
		if err := v.mayRate(); err != nil {
			return err
		}
		own, err := q.OwnConfirmedItem(ctx, ratingsdb.OwnConfirmedItemParams{OrderItemID: item, PhoneID: phone, VisitID: v.id})
		if err != nil {
			return err
		}
		if !own {
			var f valid.Fields
			f.Add("order_item_id", "invalid", "Must be a dish of an order this phone sent, confirmed and not taken off.")
			return f.Err()
		}
		err = q.AddThumb(ctx, ratingsdb.AddThumbParams{
			BranchID: v.branch, VisitID: v.id, OrderItemID: item, PhoneID: phone, Thumb: req.Thumb, RatedAt: rt.now(),
		})
		if db.IsUnique(err, "dish_ratings_once") {
			return apierr.Conflict(CodeAlreadyRated, "This phone already gave its thumb for this dish.")
		}
		if err != nil {
			return err
		}
		out, err = ratingOf(ctx, q, v, phone)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, out)
}

// branchRatings is GET /branches/{branch_id}/ratings: over every visit of
// the branch so far.
func (rt *Ratings) branchRatings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	out := BranchRatings{Waiters: []WaiterStars{}, Dishes: []DishRatings{}}
	err = rt.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := ratingsdb.New(tx)
		exists, err := q.BranchExists(ctx, branch)
		if err != nil {
			return err
		}
		if !exists {
			return apierr.NotFound("There is no such branch.")
		}
		waiters, err := q.BranchWaiters(ctx, branch)
		if err != nil {
			return err
		}
		for _, row := range waiters {
			out.Waiters = append(out.Waiters, WaiterStars(row))
		}
		dishes, err := q.BranchDishes(ctx, branch)
		if err != nil {
			return err
		}
		for _, row := range dishes {
			out.Dishes = append(out.Dishes, DishRatings(row))
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
