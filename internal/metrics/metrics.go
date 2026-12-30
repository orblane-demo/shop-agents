package metrics

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

var durationBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5}

type reqKey struct {
	method      string
	route       string
	statusClass string
}

type histEntry struct {
	counts []uint64
	sum    float64
	count  uint64
}

type Registry struct {
	service   string
	release   string
	mu        sync.Mutex
	requests  map[reqKey]uint64
	durations map[string]*histEntry
}

func NewRegistry(service, release string) *Registry {
	if release == "" {
		release = "dev"
	}
	return &Registry{
		service:   service,
		release:   release,
		requests:  make(map[reqKey]uint64),
		durations: make(map[string]*histEntry),
	}
}

func statusClass(code int) string {
	switch {
	case code >= 200 && code < 300:
		return "2xx"
	case code >= 300 && code < 400:
		return "3xx"
	case code >= 400 && code < 500:
		return "4xx"
	case code >= 500 && code < 600:
		return "5xx"
	default:
		return "other"
	}
}

func (r *Registry) Observe(method, route string, code int, d time.Duration) {
	if method != http.MethodGet && method != http.MethodPost {
		method = "OTHER"
	}
	key := reqKey{method: method, route: route, statusClass: statusClass(code)}
	sec := d.Seconds()
	if sec < 0 {
		sec = 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests[key]++
	h := r.durations[route]
	if h == nil {
		h = &histEntry{counts: make([]uint64, len(durationBuckets))}
		r.durations[route] = h
	}
	for i, b := range durationBuckets {
		if sec <= b {
			h.counts[i]++
		}
	}
	h.sum += sec
	h.count++
}

func (r *Registry) Render() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "# HELP shop_build_info Build and release metadata for this workload.\n")
	fmt.Fprintf(&b, "# TYPE shop_build_info gauge\n")
	fmt.Fprintf(&b, "shop_build_info{service=%q,release=%q} 1\n", r.service, r.release)
	fmt.Fprintf(&b, "# HELP shop_http_requests_total Total HTTP requests by route pattern and status class.\n")
	fmt.Fprintf(&b, "# TYPE shop_http_requests_total counter\n")
	keys := make([]reqKey, 0, len(r.requests))
	for k := range r.requests {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].route != keys[j].route {
			return keys[i].route < keys[j].route
		}
		if keys[i].method != keys[j].method {
			return keys[i].method < keys[j].method
		}
		return keys[i].statusClass < keys[j].statusClass
	})
	for _, k := range keys {
		fmt.Fprintf(&b, "shop_http_requests_total{service=%q,method=%q,route=%q,status_class=%q} %d\n",
			r.service, k.method, k.route, k.statusClass, r.requests[k])
	}
	fmt.Fprintf(&b, "# HELP shop_http_request_duration_seconds HTTP request latency in seconds.\n")
	fmt.Fprintf(&b, "# TYPE shop_http_request_duration_seconds histogram\n")
	routes := make([]string, 0, len(r.durations))
	for rt := range r.durations {
		routes = append(routes, rt)
	}
	sort.Strings(routes)
	for _, rt := range routes {
		h := r.durations[rt]
		for i, bound := range durationBuckets {
			fmt.Fprintf(&b, "shop_http_request_duration_seconds_bucket{service=%q,route=%q,le=\"%g\"} %d\n",
				r.service, rt, bound, h.counts[i])
		}
		fmt.Fprintf(&b, "shop_http_request_duration_seconds_bucket{service=%q,route=%q,le=\"+Inf\"} %d\n",
			r.service, rt, h.count)
		fmt.Fprintf(&b, "shop_http_request_duration_seconds_sum{service=%q,route=%q} %.6f\n",
			r.service, rt, h.sum)
		fmt.Fprintf(&b, "shop_http_request_duration_seconds_count{service=%q,route=%q} %d\n",
			r.service, rt, h.count)
	}
	return b.String()
}

func NewMux(r *Registry) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(r.Render()))
	})
	return mux
}
