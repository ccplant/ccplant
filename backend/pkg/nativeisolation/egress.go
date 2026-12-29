package nativeisolation

import "net/http"

const EgressPath = "/_native/egress"
const sessionTunnels = 8

// WithSessionLimit wraps the shared manager handler once per isolated session.
func WithSessionLimit(h http.Handler) http.Handler {
	if h == nil {
		return nil
	}
	slots := make(chan struct{}, sessionTunnels)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
			h.ServeHTTP(w, r)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
}
