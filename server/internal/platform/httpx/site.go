package httpx

import (
	"net/http"
	"strings"
)

// CrossSite reports a request that another site made the browser send. A
// browser marks every request with Sec-Fetch-Site; the pages' own are
// "same-origin". A cookie that is SameSite=Strict is already kept off such
// requests; a route that a cookie logs in refuses them a second time, for a
// browser that ignores SameSite. A request with no Sec-Fetch-Site (an old
// browser, a program) is not one: SameSite is the guard there.
func CrossSite(r *http.Request) bool {
	site := strings.ToLower(r.Header.Get("Sec-Fetch-Site"))
	return site != "" && site != "same-origin"
}
