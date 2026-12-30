package health

import (
	"encoding/json"
	"net/http"
)

// Paths of the endpoints Register adds.
const (
	PathHealthz = "/healthz"
	PathReadyz  = "/readyz"
	PathStatus  = "/status"
)

// Register adds the health endpoints to mux. source is called for each request that needs the
// snapshot and must be safe for concurrent use.
//
//   - GET /healthz answers 200 while the process can answer at all.
//   - GET /readyz answers 200 when at least one upstream is usable and the server is not draining,
//     and otherwise 503 with the reason in one short JSON object.
//   - GET /status answers 200 with the whole Snapshot, ready or not: it reports, and /readyz decides.
//
// None of them carries credential material: a Snapshot holds fixed words, counts, times and the
// configured names of the upstreams and profiles.
func Register(mux *http.ServeMux, source func() Snapshot) {
	mux.HandleFunc("GET "+PathHealthz, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"alive": true})
	})
	mux.HandleFunc("GET "+PathReadyz, func(w http.ResponseWriter, _ *http.Request) {
		snapshot := source()
		if snapshot.Ready {
			writeJSON(w, http.StatusOK, map[string]bool{"ready": true})
			return
		}
		writeJSON(w, http.StatusServiceUnavailable, struct {
			Ready  bool   `json:"ready"`
			Reason string `json:"reason"`
		}{Ready: false, Reason: snapshot.Reason})
	})
	mux.HandleFunc("GET "+PathStatus, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, source())
	})
}

// writeJSON writes one JSON object that no cache may keep.
func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	// A failed write means the client went away; there is nobody to tell.
	_ = json.NewEncoder(w).Encode(value)
}
