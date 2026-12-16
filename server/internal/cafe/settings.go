package cafe

import (
	"net/http"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe/cafedb"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// Cafe matches the Cafe schema in contract/openapi.yaml.
type Cafe struct {
	Name      string   `json:"name"`
	Address   string   `json:"address"`
	Languages []string `json:"languages"`
	Calendar  string   `json:"calendar"`
	VATRateBP int32    `json:"vat_rate_bp"`
	// LogoURL is the cafe's one logo, shown in every branch; null for none.
	LogoURL *string `json:"logo_url"`
}

func cafeOf(c cafedb.Cafe) Cafe {
	return Cafe{Name: c.Name, Address: c.Address, Languages: c.Languages, Calendar: c.Calendar, VATRateBP: c.VatRateBp, LogoURL: PhotoURL(c.Logo)}
}

// The values the contract allows. The database checks them too.
var (
	languages = map[string]bool{"en": true, "am": true}
	calendars = map[string]bool{"ethiopian": true, "gregorian": true}
)

// The largest VAT rate, in hundredths of a percent: 100%.
const maxVATRateBP = 10000

// getCafe answers with the cafe's settings. Every screen reads them when it
// starts: the calendar decides how dates are shown, the VAT rate how a bill
// is split.
func (h *handlers) getCafe(w http.ResponseWriter, r *http.Request) error {
	// No row is a fault: nobody can log in before "goomcafe setup" has made
	// the cafe.
	c, err := h.q.GetCafe(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, cafeOf(c))
}

type cafeUpdate struct {
	Name      httpx.Optional[string]   `json:"name"`
	Address   httpx.Optional[string]   `json:"address"`
	Languages httpx.Optional[[]string] `json:"languages"`
	Calendar  httpx.Optional[string]   `json:"calendar"`
	VATRateBP httpx.Optional[int32]    `json:"vat_rate_bp"`
}

// updateCafe changes the cafe's settings. A new VAT rate counts from the
// next order: orders and payments keep the rate they were made with (B3).
func (h *handlers) updateCafe(w http.ResponseWriter, r *http.Request) error {
	var req cafeUpdate
	if err := httpx.DecodePatch(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.Name.Set {
		req.Name.Value = v.Name("name", req.Name.Value)
	}
	if req.Address.Set {
		req.Address.Value = v.Text("address", req.Address.Value, valid.AddressMax)
	}
	if req.Languages.Set {
		checkLanguages(&v, req.Languages.Value)
	}
	if req.Calendar.Set && !calendars[req.Calendar.Value] {
		v.Add("calendar", "invalid", `Must be "ethiopian" or "gregorian".`)
	}
	if req.VATRateBP.Set {
		v.Range("vat_rate_bp", int64(req.VATRateBP.Value), 0, maxVATRateBP)
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	var c cafedb.Cafe
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		q := cafedb.New(tx)
		old, err := q.GetCafeForUpdate(ctx)
		if err != nil {
			return err
		}
		p := cafedb.UpdateCafeParams{
			Name:      old.Name,
			Address:   old.Address,
			Languages: old.Languages,
			Calendar:  old.Calendar,
			VatRateBp: old.VatRateBp,
		}
		if req.Name.Set {
			p.Name = req.Name.Value
		}
		if req.Address.Set {
			p.Address = req.Address.Value
		}
		if req.Languages.Set {
			p.Languages = req.Languages.Value
		}
		if req.Calendar.Set {
			p.Calendar = req.Calendar.Value
		}
		if req.VATRateBP.Set {
			p.VatRateBp = req.VATRateBP.Value
		}
		c, err = q.UpdateCafe(ctx, p)
		if err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionCafeUpdated,
			ThingType: audit.ThingCafe,
			Details: audit.Details{}.
				Change("name", old.Name, c.Name).
				Change("address", old.Address, c.Address).
				Change("languages", old.Languages, c.Languages).
				Change("calendar", old.Calendar, c.Calendar).
				Change("vat_rate_bp", old.VatRateBp, c.VatRateBp),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, cafeOf(c))
}

// checkLanguages: at least one, each one known, none twice. The first is
// the one the guest page shows first.
func checkLanguages(v *valid.Fields, list []string) {
	if len(list) == 0 {
		v.Add("languages", "required", "At least one language.")
		return
	}
	seen := map[string]bool{}
	for _, l := range list {
		switch {
		case !languages[l]:
			v.Add("languages", "invalid", `Each language is "en" or "am".`)
			return
		case seen[l]:
			v.Add("languages", "duplicate", "A language is listed twice.")
			return
		}
		seen[l] = true
	}
}
