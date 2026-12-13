package httpapi

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/atrium-platform/atrium/internal/platform/config"
)

func TestMetricsEndpointDisabledWithoutToken(t *testing.T) {
	server := &Server{cfg: &config.Config{}, metrics: newRequestMetrics()}
	recorder := httptest.NewRecorder()
	server.metricsEndpoint(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestMetricsEndpointRejectsWrongToken(t *testing.T) {
	digest := sha256.Sum256([]byte("secret"))
	server := &Server{cfg: &config.Config{MetricsTokenHash: digest[:]}, metrics: newRequestMetrics()}
	recorder := httptest.NewRecorder()
	server.metricsEndpoint(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d", recorder.Code)
	}
}

func TestMetricsMiddlewareLabelsByPattern(t *testing.T) {
	m := newRequestMetrics()
	router := chi.NewRouter()
	router.Use(m.middleware)
	router.Get("/users/{userID}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})
	server := httptest.NewServer(router)
	defer server.Close()
	response, err := http.Get(server.URL + "/users/9f8c1b0e-2b4a-4c1d-8e22-000000000001")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d", response.StatusCode)
	}
	families, err := m.registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, family := range families {
		if family.GetName() != "atrium_account_http_requests_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			labels := map[string]string{}
			for _, label := range metric.GetLabel() {
				labels[label.GetName()] = label.GetValue()
			}
			if strings.Contains(labels["route"], "9f8c1b0e") {
				t.Fatalf("raw path leaked into route label: %+v", labels)
			}
			if labels["route"] == "/users/{userID}" && labels["status"] == "204" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("request metric with route pattern was not recorded")
	}
}

func TestRouteLabelBounded(t *testing.T) {
	if got := routeLabel(""); got != "unmatched" {
		t.Fatalf("empty route pattern = %q", got)
	}
	pattern := "/admin/v1/users/{userID}/sessions/{sessionID}"
	if got := routeLabel(pattern); got != pattern {
		t.Fatalf("route pattern = %q", got)
	}
	if strings.Contains(routeLabel(""), "/") {
		t.Fatal("unmatched label must not contain a raw path")
	}
}
