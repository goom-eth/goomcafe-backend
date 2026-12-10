package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"

	"goomcafe.et/server/internal/platform/apierr"
)

// DefaultMaxBody is the largest JSON body DecodeJSON accepts.
const DefaultMaxBody int64 = 1 << 20 // 1 MiB

// DecodeJSON reads the request body into dst. It is strict on purpose:
//
//   - the Content-Type must be application/json. Besides catching mistakes,
//     this stops other websites from posting to the API with a guest's
//     cookie, because a browser must ask permission before sending JSON
//     across sites and the server never grants it;
//   - the body may be at most DefaultMaxBody;
//   - unknown fields are refused. The app and the pages are generated from
//     the contract and ship with the server, so an unknown field is a bug;
//   - exactly one JSON value is allowed.
//
// The errors it returns are ready to send (package apierr).
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	return DecodeJSONLimit(w, r, dst, DefaultMaxBody)
}

// DecodeApp is DecodeJSON for the waiter app's routes. Its contract answers
// any body outside the schema with bad_request (400), whatever was wrong
// with it.
func DecodeApp(w http.ResponseWriter, r *http.Request, dst any) error {
	err := DecodeJSON(w, r, dst)
	var e *apierr.Error
	if errors.As(err, &e) && e.Status < http.StatusInternalServerError {
		return apierr.BadRequest(e.Message)
	}
	return err
}

// DecodeJSONLimit is DecodeJSON with another size limit, in bytes.
func DecodeJSONLimit(w http.ResponseWriter, r *http.Request, dst any, limit int64) error {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "application/json" {
		return apierr.UnsupportedMediaType()
	}

	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()

	if err := dec.Decode(dst); err != nil {
		return decodeError(err, limit)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return apierr.BodyTooLarge(limit)
		}
		return apierr.InvalidJSON("The body must hold one JSON value and nothing after it.")
	}
	return nil
}

// decodeError turns a decoding error into a message that helps the caller
// without repeating any value from the body.
func decodeError(err error, limit int64) error {
	var (
		tooLarge  *http.MaxBytesError
		syntaxErr *json.SyntaxError
		typeErr   *json.UnmarshalTypeError
	)
	switch {
	case errors.As(err, &tooLarge):
		return apierr.BodyTooLarge(limit)
	case errors.Is(err, io.EOF):
		return apierr.InvalidJSON("The body is empty.")
	case errors.Is(err, io.ErrUnexpectedEOF):
		return apierr.InvalidJSON("The JSON ends too early.")
	case errors.As(err, &syntaxErr):
		return apierr.InvalidJSON(fmt.Sprintf("The JSON is not valid near byte %d.", syntaxErr.Offset))
	case errors.As(err, &typeErr):
		if typeErr.Field != "" {
			return apierr.InvalidJSON(fmt.Sprintf("Field %q has the wrong type; expected %s.", typeErr.Field, typeErr.Type))
		}
		return apierr.InvalidJSON(fmt.Sprintf("The body has the wrong type; expected %s.", typeErr.Type))
	}
	// encoding/json has no error type for this one.
	if name, ok := strings.CutPrefix(err.Error(), "json: unknown field "); ok {
		return apierr.InvalidJSON(fmt.Sprintf("Unknown field %s.", name))
	}
	return apierr.InvalidJSON("The body could not be read as JSON.")
}
