package httpx

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/logx"
)

const contentTypeJSON = "application/json; charset=utf-8"

// JSON writes v as the response body with the given status. The body is
// encoded before anything is sent, so an encoding failure still becomes a
// proper error response.
func JSON(w http.ResponseWriter, status int, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return apierr.Internal(fmt.Errorf("encode response: %w", err))
	}
	w.Header().Set("Content-Type", contentTypeJSON)
	w.WriteHeader(status)
	_, _ = w.Write(append(b, '\n'))
	return nil
}

// NoContent answers 204.
func NoContent(w http.ResponseWriter) error {
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// WriteError is the only place an error response is written, so every error
// has the same format (package apierr). Handlers do not call it: they return
// the error.
//
// The cause of a server error is logged here, with the request ID. Client
// errors are not logged one by one; the access log line carries their code.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	e := apierr.From(err)
	ctx := r.Context()
	st := stateFrom(ctx)
	if st != nil {
		st.setErrCode(string(e.Code))
	}

	if e.Status >= http.StatusInternalServerError && e.Cause() != nil {
		logx.From(ctx).LogAttrs(ctx, slog.LevelError, "request failed",
			slog.String("code", string(e.Code)),
			slog.Any("err", e.Cause()))
	}

	if st != nil && st.rec != nil && st.rec.wrote {
		// The response has started. Its status cannot change any more.
		return
	}
	for k, vs := range e.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	b, merr := json.Marshal(e.Body(RequestID(ctx)))
	if merr != nil {
		// Only possible if a feature put something unencodable in Details.
		logx.From(ctx).LogAttrs(ctx, slog.LevelError, "error body not encodable", slog.Any("err", merr))
		e = apierr.Internal(nil)
		b, _ = json.Marshal(e.Body(RequestID(ctx)))
	}
	w.Header().Set("Content-Type", contentTypeJSON)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(e.Status)
	_, _ = w.Write(append(b, '\n'))
}
