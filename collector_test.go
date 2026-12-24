package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPodAPIListsAllPages(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Errorf("unexpected Authorization header: %q", r.Header.Get("Authorization"))
		}

		if r.URL.Query().Get("limit") != "500" {
			t.Errorf("unexpected limit: %q", r.URL.Query().Get("limit"))
		}
		if requests == 1 {
			_, _ = io.WriteString(w, `{"metadata":{"continue":"next"},"items":[{"metadata":{"name":"first","namespace":"one"}}]}`)
			return
		}
		if r.URL.Query().Get("continue") != "next" {
			t.Errorf("unexpected continue token: %q", r.URL.Query().Get("continue"))
		}
		_, _ = io.WriteString(w, `{"metadata":{},"items":[{"metadata":{"name":"second","namespace":"two"}}]}`)
	}))
	defer server.Close()

	api := &podAPI{client: server.Client(), server: server.URL, tokenFile: tokenFile}
	pods, err := api.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("got %d requests, want 2", requests)
	}
	if len(pods) != 2 || pods[0].Metadata.Name != "first" || pods[1].Metadata.Name != "second" {
		t.Fatalf("unexpected pods: %#v", pods)
	}
}

func TestLoadKubernetesConfigUsesStandardHTTPSVariables(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}

	_, server, _, err := loadKubernetesConfig("127.0.0.1", "6443", tokenFile)
	if err != nil {
		t.Fatal(err)
	}
	if server != "https://127.0.0.1:6443" {
		t.Fatalf("got server %q, want %q", server, "https://127.0.0.1:6443")
	}
}

func TestPodAPIRefreshesTokenFile(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("old-token"), 0600); err != nil {
		t.Fatal(err)
	}

	var requests int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		expectedToken := "Bearer old-token"
		if requests == 2 {
			expectedToken = "Bearer new-token"
		}
		if authorization := r.Header.Get("Authorization"); authorization != expectedToken {
			t.Errorf("request %d Authorization: got %q, want %q", requests, authorization, expectedToken)
		}
		if requests == 1 {
			if err := os.WriteFile(tokenFile, []byte("new-token"), 0600); err != nil {
				t.Error(err)
			}
			_, _ = io.WriteString(w, `{"metadata":{"continue":"next"},"items":[]}`)
			return
		}
		_, _ = io.WriteString(w, `{"metadata":{},"items":[]}`)
	}))
	defer server.Close()

	api := &podAPI{
		client:    server.Client(),
		server:    server.URL,
		tokenFile: tokenFile,
	}
	if _, err := api.List(context.Background()); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("got %d requests, want 2", requests)
	}
}

func TestMetricsHandler(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0600); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{
			"items":[{
				"metadata":{"name":"api","namespace":"production"},
				"status":{"phase":"Running"},
				"spec":{
					"containers":[{
						"name":"server",
						"resources":{
							"requests":{"cpu":"250m","memory":"64Mi"},
							"limits":{"cpu":"1","memory":"128Mi"}
						}
					}],
					"initContainers":[{
						"name":"migrate",
						"resources":{"requests":{"cpu":"100m"}}
					}]
				}
			}]
		}`)
	}))
	defer server.Close()

	api := &podAPI{client: server.Client(), server: server.URL, tokenFile: tokenFile}
	recorder := httptest.NewRecorder()
	metricsHandler(api).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("got status %d: %s", recorder.Code, recorder.Body.String())
	}
	expected := strings.Join([]string{
		"# HELP k8s_pod_container_resource_requests requested kubernetes resources by pod container.",
		"# TYPE k8s_pod_container_resource_requests gauge",
		"# HELP k8s_pod_container_resource_limits kubernetes resource limits by pod container.",
		"# TYPE k8s_pod_container_resource_limits gauge",
		`k8s_pod_container_resource_limits{namespace="production",pod="api",status="running",container="server",resource="cpu"} 1`,
		`k8s_pod_container_resource_limits{namespace="production",pod="api",status="running",container="server",resource="memory"} 1.34217728e+08`,
		`k8s_pod_container_resource_requests{namespace="production",pod="api",status="running",container="migrate",resource="cpu"} 0.1`,
		`k8s_pod_container_resource_requests{namespace="production",pod="api",status="running",container="server",resource="cpu"} 0.25`,
		`k8s_pod_container_resource_requests{namespace="production",pod="api",status="running",container="server",resource="memory"} 6.7108864e+07`,
		"",
	}, "\n")
	if recorder.Body.String() != expected {
		t.Fatalf("unexpected metrics:\n%s", recorder.Body.String())
	}
}

func TestRequestLogger(t *testing.T) {
	var logs bytes.Buffer
	originalOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() {
		log.SetOutput(originalOutput)
	})

	handler := requestLogger(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/test", nil))

	if recorder.Code != http.StatusCreated {
		t.Fatalf("got status %d, want %d", recorder.Code, http.StatusCreated)
	}
	logLine := logs.String()
	if !strings.Contains(logLine, "method=POST") ||
		!strings.Contains(logLine, "path=/test") ||
		!strings.Contains(logLine, "status=201") {
		t.Fatalf("unexpected request log: %q", logLine)
	}
}

func TestParseQuantity(t *testing.T) {
	tests := map[string]float64{
		"250m": 0.25,
		"64Mi": 64 * 1024 * 1024,
		"1e3":  1000,
		"2G":   2e9,
	}
	for quantity, expected := range tests {
		actual, err := parseQuantity(quantity)
		if err != nil {
			t.Fatalf("parse %q: %v", quantity, err)
		}
		if actual != expected {
			t.Errorf("parse %q: got %v, want %v", quantity, actual, expected)
		}
	}
}
