// Package accesstest gives a feature's tests a guard, so that they can call
// the feature's routes as a chosen person without logging in.
//
// It is for tests only. The server's real guard is auth.Service.Guard.
package accesstest

import (
	"net/http"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/httpx"
)

// As returns a guard that treats every request as coming from who. It
// applies the levels exactly as the real guard does: a caller below the
// level gets forbidden. With a nil who, nobody is logged in: only public
// routes pass, and the others answer unauthorized.
func As(who *actor.Actor) access.Guard {
	return func(level access.Level) httpx.Middleware {
		return func(next http.Handler) http.Handler {
			if level == access.Public {
				return next
			}
			return httpx.HandlerFunc(func(w http.ResponseWriter, r *http.Request) error {
				if who == nil {
					return apierr.Unauthorized("Log in first.")
				}
				if !access.Allows(level, who.Role) {
					return apierr.Forbidden("Your role may not do this.")
				}
				next.ServeHTTP(w, r.WithContext(actor.With(r.Context(), *who)))
				return nil
			})
		}
	}
}
