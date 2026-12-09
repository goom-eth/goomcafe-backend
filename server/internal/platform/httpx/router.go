package httpx

import (
	"net/http"
	"slices"
	"strings"

	"goomcafe.et/server/internal/platform/apierr"
)

// HandlerFunc is a handler that returns its error instead of writing it.
// The router turns the error into the standard error response.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

// ServeHTTP makes HandlerFunc an http.Handler.
func (f HandlerFunc) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := f(w, r); err != nil {
		WriteError(w, r, err)
	}
}

// Middleware wraps a handler.
type Middleware func(http.Handler) http.Handler

// Chain wraps h so that the first middleware is the outermost.
func Chain(h http.Handler, mws ...Middleware) http.Handler {
	for _, mw := range slices.Backward(mws) {
		h = mw(h)
	}
	return h
}

// Router is a thin layer over the standard http.ServeMux. It adds groups
// (a path prefix plus middleware), handlers that return errors, and 404 and
// 405 answers in the standard error format.
//
// Paths use the ServeMux syntax: "/tables/{id}" matches one segment and
// r.PathValue("id") reads it; a path ending in "/" matches everything below
// it; "/{$}" matches the group's root exactly.
type Router struct {
	mux    *http.ServeMux
	prefix string
	mws    []Middleware
}

// NewRouter returns an empty router.
func NewRouter() *Router {
	return &Router{mux: http.NewServeMux()}
}

// Group returns a router for the paths under prefix. Its middleware runs
// after the parent's, for the routes registered on the group only.
func (rt *Router) Group(prefix string, mws ...Middleware) *Router {
	if prefix != "" && (!strings.HasPrefix(prefix, "/") || strings.HasSuffix(prefix, "/")) {
		panic("httpx: group prefix " + prefix + ` must start with "/" and not end with "/"`)
	}
	return &Router{
		mux:    rt.mux,
		prefix: rt.prefix + prefix,
		mws:    append(append([]Middleware(nil), rt.mws...), mws...),
	}
}

// Prefix returns the path under which this router registers: "" for the root,
// "/api/v1" for the API group.
func (rt *Router) Prefix() string { return rt.prefix }

// With returns a router at the same prefix with more middleware.
func (rt *Router) With(mws ...Middleware) *Router { return rt.Group("", mws...) }

// Handle registers h for one method and path. A route that is registered
// twice, or that conflicts with another, panics when the server starts.
func (rt *Router) Handle(method, path string, h HandlerFunc) {
	if method == "" || strings.ContainsAny(method, " \t") {
		panic("httpx: bad method " + method)
	}
	rt.mux.Handle(method+" "+rt.join(path), Chain(h, rt.mws...))
}

// Get registers a GET (and HEAD) route.
func (rt *Router) Get(path string, h HandlerFunc) { rt.Handle(http.MethodGet, path, h) }

// Post registers a POST route.
func (rt *Router) Post(path string, h HandlerFunc) { rt.Handle(http.MethodPost, path, h) }

// Put registers a PUT route.
func (rt *Router) Put(path string, h HandlerFunc) { rt.Handle(http.MethodPut, path, h) }

// Patch registers a PATCH route.
func (rt *Router) Patch(path string, h HandlerFunc) { rt.Handle(http.MethodPatch, path, h) }

// Delete registers a DELETE route.
func (rt *Router) Delete(path string, h HandlerFunc) { rt.Handle(http.MethodDelete, path, h) }

// Mount registers a plain http.Handler for every method under path. It is
// for whole subtrees, such as the built staff pages under "/staff/".
func (rt *Router) Mount(path string, h http.Handler) {
	rt.mux.Handle(rt.join(path), Chain(h, rt.mws...))
}

func (rt *Router) join(path string) string {
	if path != "" && !strings.HasPrefix(path, "/") {
		panic("httpx: path " + path + ` must start with "/"`)
	}
	full := rt.prefix + path
	if full == "" {
		panic("httpx: empty path")
	}
	return full
}

// ServeHTTP routes the request. Paths that match nothing get 404, and paths
// that exist under another method get 405, both in the standard format.
func (rt *Router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h, pattern := rt.mux.Handler(r)
	if pattern == "" {
		// No route. Ask the mux what it would answer, and say it our way.
		p := &probe{header: http.Header{}}
		h.ServeHTTP(p, r)
		switch {
		case p.status == http.StatusMethodNotAllowed:
			WriteError(w, r, apierr.MethodNotAllowed(p.header.Get("Allow")))
		case p.status >= 300 && p.status < 400 && p.header.Get("Location") != "":
			// The mux redirects paths such as "//api" to their clean form.
			w.Header().Set("Location", p.header.Get("Location"))
			w.WriteHeader(p.status)
		default:
			WriteError(w, r, apierr.NotFound("There is nothing at this address."))
		}
		return
	}
	if st := stateFrom(r.Context()); st != nil {
		st.setRoute(pattern)
	}
	rt.mux.ServeHTTP(w, r)
}
