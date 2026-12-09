package httpx

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"

	"goomcafe.et/server/internal/platform/apierr"
)

// A PATCH changes only the fields that are sent. A field that is left out
// stays as it is, and null is accepted only where the contract says so
// (contract/openapi.yaml, "Conventions"). Go's own decoding cannot tell a
// field that is left out from one sent as null, so a PATCH body uses these
// two types for its fields:
//
//	type branchUpdate struct {
//	    Name    httpx.Optional[string] `json:"name"`
//	    Address httpx.Optional[string] `json:"address"`
//	    NameAm  httpx.Nullable[string] `json:"name_am"` // null clears it
//	}
//
// and is read with DecodePatch.

// Optional is a field of a PATCH body that may be left out, but not sent as
// null.
type Optional[T any] struct {
	// Set is true when the field was in the body.
	Set bool
	// Value is what was sent.
	Value T

	null bool
}

// UnmarshalJSON is called only for a field that is in the body.
func (o *Optional[T]) UnmarshalJSON(b []byte) error {
	o.Set = true
	if string(b) == "null" {
		o.null = true
		return nil
	}
	return json.Unmarshal(b, &o.Value)
}

func (o *Optional[T]) patchState() (set, null, nullable bool) { return o.Set, o.null, false }

// Nullable is a field of a PATCH body that may be left out, sent with a
// value, or sent as null to clear it.
type Nullable[T any] struct {
	// Set is true when the field was in the body.
	Set bool
	// Null is true when it was sent as null.
	Null bool
	// Value is what was sent, when it was not null.
	Value T
}

// UnmarshalJSON is called only for a field that is in the body.
func (n *Nullable[T]) UnmarshalJSON(b []byte) error {
	n.Set = true
	if string(b) == "null" {
		n.Null = true
		return nil
	}
	return json.Unmarshal(b, &n.Value)
}

func (n *Nullable[T]) patchState() (set, null, nullable bool) { return n.Set, n.Null, true }

// Ptr returns the value to store: nil when the field was sent as null.
// Call it only when Set is true.
func (n Nullable[T]) Ptr() *T {
	if n.Null {
		return nil
	}
	v := n.Value
	return &v
}

type patchField interface {
	patchState() (set, null, nullable bool)
}

// DecodePatch reads a PATCH body into dst, a pointer to a struct whose
// fields are Optional or Nullable. On top of DecodeJSON it answers
// validation_failed when:
//
//   - no field was sent: a PATCH must change something;
//   - an Optional field was sent as null.
func DecodePatch(w http.ResponseWriter, r *http.Request, dst any) error {
	if err := DecodeJSON(w, r, dst); err != nil {
		return err
	}

	v := reflect.ValueOf(dst)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		panic("httpx.DecodePatch: dst must be a pointer to a struct")
	}
	v = v.Elem()

	var problems []apierr.Field
	sent := 0
	for i := 0; i < v.NumField(); i++ {
		field := v.Type().Field(i)
		f, ok := v.Field(i).Addr().Interface().(patchField)
		if !ok {
			panic("httpx.DecodePatch: field " + field.Name + " is not Optional or Nullable")
		}
		set, null, nullable := f.patchState()
		if !set {
			continue
		}
		sent++
		if null && !nullable {
			problems = append(problems, apierr.Field{
				Field:   jsonName(field),
				Code:    "null_not_allowed",
				Message: "This field cannot be null. Leave it out to keep it as it is.",
			})
		}
	}
	if sent == 0 {
		return apierr.Validation(apierr.Field{
			Field:   "",
			Code:    "nothing_to_change",
			Message: "Send at least one field to change.",
		})
	}
	if len(problems) > 0 {
		return apierr.Validation(problems...)
	}
	return nil
}

func jsonName(f reflect.StructField) string {
	name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
	if name == "" {
		return f.Name
	}
	return name
}
