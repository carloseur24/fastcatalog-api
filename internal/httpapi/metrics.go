package httpapi

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"time"
)

// metrics are process-wide counters exposed at /metrics in Prometheus text
// format. No dependency, no labels: the useful signals here are volume, error
// rate and latency, and nginx already provides per-path detail.
type metrics struct {
	requests atomic.Int64
	errors   atomic.Int64
	duration atomic.Int64
}

func (m *metrics) observe(status int, elapsed time.Duration) {
	m.requests.Add(1)
	if status >= 500 {
		m.errors.Add(1)
	}
	m.duration.Add(elapsed.Milliseconds())
}

func (s *server) metricsHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")

	cached := 0
	if s.deps.Catalog != nil {
		cached = s.deps.Catalog.Len()
	}

	_, _ = fmt.Fprintf(w, "# HELP fastcatalog_http_requests_total HTTP requests served.\n")
	_, _ = fmt.Fprintf(w, "# TYPE fastcatalog_http_requests_total counter\n")
	_, _ = fmt.Fprintf(w, "fastcatalog_http_requests_total %d\n", s.metrics.requests.Load())

	_, _ = fmt.Fprintf(w, "# HELP fastcatalog_http_errors_total Responses with status >= 500.\n")
	_, _ = fmt.Fprintf(w, "# TYPE fastcatalog_http_errors_total counter\n")
	_, _ = fmt.Fprintf(w, "fastcatalog_http_errors_total %d\n", s.metrics.errors.Load())

	_, _ = fmt.Fprintf(w, "# HELP fastcatalog_http_request_duration_ms_total Cumulative request duration.\n")
	_, _ = fmt.Fprintf(w, "# TYPE fastcatalog_http_request_duration_ms_total counter\n")
	_, _ = fmt.Fprintf(w, "fastcatalog_http_request_duration_ms_total %d\n", s.metrics.duration.Load())

	_, _ = fmt.Fprintf(w, "# HELP fastcatalog_catalog_cached_tenants Tenants with a warm snapshot.\n")
	_, _ = fmt.Fprintf(w, "# TYPE fastcatalog_catalog_cached_tenants gauge\n")
	_, _ = fmt.Fprintf(w, "fastcatalog_catalog_cached_tenants %d\n", cached)
}

// statusRecorder captures the status code for the metrics middleware.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(body)
}

func (s *server) observe(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started := time.Now()
		recorder := &statusRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)

		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		s.metrics.observe(status, time.Since(started))
	})
}
