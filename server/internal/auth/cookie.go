package auth

import (
	"net/http"
	"strings"
	"time"
)

// The staff pages keep their login in a cookie (point 3 of the backend plan,
// as the contract has it). A browser's own open line, EventSource, cannot
// send a header, so a token kept by the page could not open GET /events;
// the browser sends a cookie by itself. The page's scripts cannot read it
// (HttpOnly), and other sites cannot make the browser send it
// (SameSite=Strict). The waiter app keeps its token and sends the header.

// loginCookie is the cookie's name, as the contract has it.
const loginCookie = "goomcafe_login"

// cookiePath covers every version of the API, and nothing else of the site.
const cookiePath = "/api/"

// hand gives a new login to the screen that asked: as a cookie, then the
// answer's token is nil; or as the answer's token.
func (s *Service) hand(w http.ResponseWriter, token string, expiresAt time.Time, cookie bool) *string {
	if !cookie {
		return &token
	}
	http.SetCookie(w, &http.Cookie{
		Name:     loginCookie,
		Value:    token,
		Path:     cookiePath,
		Expires:  expiresAt,
		MaxAge:   int(expiresAt.Sub(s.clock.Now()).Seconds()),
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	return nil
}

// loginToken returns the request's token: from the Authorization header, or
// else from the login cookie. byCookie says it came from the cookie.
func loginToken(r *http.Request) (token string, ok, byCookie bool) {
	if h := r.Header.Get("Authorization"); h != "" {
		token, ok = bearer(h)
		return token, ok, false
	}
	c, err := r.Cookie(loginCookie)
	if err != nil || c.Value == "" {
		return "", false, false
	}
	return c.Value, true, true
}

// crossSite reports a request that another site made the browser send. A
// browser marks every request with Sec-Fetch-Site; the staff pages' own are
// "same-origin". SameSite=Strict already keeps the cookie off such
// requests; this refuses them a second time, for a browser that ignores it.
// A request with no Sec-Fetch-Site (an old browser, a program) is let
// through: SameSite is the guard there.
func crossSite(r *http.Request) bool {
	site := strings.ToLower(r.Header.Get("Sec-Fetch-Site"))
	return site != "" && site != "same-origin"
}

// logout ends a staff page's login cookie. It needs no login, so that a page
// whose login ended can still clear its cookie, and answers 204 either way.
// The login itself stops at its time, or at once when the person is
// switched off or given a new PIN or password.
func (s *Service) logout(w http.ResponseWriter, r *http.Request) error {
	http.SetCookie(w, &http.Cookie{
		Name:     loginCookie,
		Value:    "",
		Path:     cookiePath,
		MaxAge:   -1,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteStrictMode,
	})
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// Recheck asks again whether the request's login still holds: the person
// still active, with the same role, branch and PIN, and their phone still
// joined. An open line calls it now and then, and closes when it fails.
func (s *Service) Recheck(r *http.Request) error {
	_, err := s.authenticate(r)
	return err
}
