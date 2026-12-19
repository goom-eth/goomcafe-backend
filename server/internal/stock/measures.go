package stock

// The cafe's own measures (19 December 2026). Stock is always kept in whole
// numbers of an ingredient's base unit; the measures are how people call and
// type it:
//
//   - a counted ingredient may have a name for one of it: "tray" instead of
//     "piece";
//   - any ingredient may come in packs, each with a name and how many of the
//     base unit it holds: a box of 24 pieces, a sack of 50,000 g.
//
// A pack changed later changes what is typed from then on, and no record.

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/stock/stockdb"
)

// The limits of the contract.
const (
	maxPacks    = 5
	maxPackSize = 10_000_000
	maxUnitName = 30
)

// Pack matches the ManageIngredientPack schema: a larger measure an
// ingredient comes in, and how many of its base unit it holds.
type Pack struct {
	Name   string  `json:"name"`
	NameAm *string `json:"name_am"`
	Size   int64   `json:"size"`
}

// packsOf reads the packs as the database keeps them: always a list.
func packsOf(raw []byte) ([]Pack, error) {
	packs := []Pack{}
	if err := json.Unmarshal(raw, &packs); err != nil {
		return nil, fmt.Errorf("stock: an ingredient's packs: %w", err)
	}
	if packs == nil {
		packs = []Pack{}
	}
	return packs, nil
}

func packsJSON(packs []Pack) ([]byte, error) {
	if packs == nil {
		packs = []Pack{}
	}
	return json.Marshal(packs)
}

func manageIngredientOf(r stockdb.CafeIngredientsRow) (ManageIngredient, error) {
	packs, err := packsOf(r.Packs)
	return ManageIngredient{ID: r.ID, Name: r.Name, NameAm: r.NameAm, Unit: r.Unit, Kind: r.Kind,
		UnitName: r.UnitName, UnitNameAm: r.UnitNameAm, Packs: packs}, err
}

// shortName is the name of a measure: 1 to maxUnitName characters.
func shortName(v *valid.Fields, field, name string) string {
	name = v.Name(field, name)
	if len([]rune(name)) > maxUnitName {
		v.Add(field, "too_long", "At most "+strconv.Itoa(maxUnitName)+" characters.")
	}
	return name
}

func shortNameAm(v *valid.Fields, field string, name *string) *string {
	name = v.OptionalName(field, name)
	if name != nil && len([]rune(*name)) > maxUnitName {
		v.Add(field, "too_long", "At most "+strconv.Itoa(maxUnitName)+" characters.")
	}
	return name
}

// readMeasures checks the measures of an ingredient of this unit, in place.
func readMeasures(v *valid.Fields, req *cafeIngredientWrite) {
	switch {
	case req.UnitName == nil || strings.TrimSpace(*req.UnitName) == "":
		req.UnitName = nil
		if req.UnitNameAm != nil && strings.TrimSpace(*req.UnitNameAm) != "" {
			v.Add("unit_name", "required", "Its English name is required.")
		}
		req.UnitNameAm = nil
	case req.Unit != "piece":
		v.Add("unit_name", "invalid", `Only an ingredient counted in "piece" has a name of its own for one.`)
	default:
		name := shortName(v, "unit_name", *req.UnitName)
		req.UnitName = &name
		req.UnitNameAm = shortNameAm(v, "unit_name_am", req.UnitNameAm)
	}
	if len(req.Packs) > maxPacks {
		v.Add("packs", "too_many", "At most "+strconv.Itoa(maxPacks)+" packs.")
		return
	}
	seen := map[string]bool{}
	if req.UnitName != nil {
		seen[strings.ToLower(*req.UnitName)] = true
	}
	for i := range req.Packs {
		p, at := &req.Packs[i], "packs."+strconv.Itoa(i)
		p.Name = shortName(v, at+".name", p.Name)
		p.NameAm = shortNameAm(v, at+".name_am", p.NameAm)
		v.Range(at+".size", p.Size, 2, maxPackSize)
		if key := strings.ToLower(p.Name); p.Name != "" && seen[key] {
			v.Add(at+".name", "duplicate", "Each measure has its own name.")
		} else {
			seen[key] = true
		}
	}
}

// packWords is the packs as the audit log tells them: "box 24, crate 12".
func packWords(packs []Pack) string {
	words := make([]string, len(packs))
	for i, p := range packs {
		words[i] = p.Name + " " + strconv.FormatInt(p.Size, 10)
	}
	return strings.Join(words, ", ")
}

// text is a name for the audit log: nil for none.
func text(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
