package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const serviceAccountDirectory = "/var/run/secrets/kubernetes.io/serviceaccount"

func main() {
	listenAddress := flag.String("listen-address", ":8080", "Address for the http server.")
	metricsPath := flag.String("metrics-path", "/metrics", "Http path for prometheus metrics.")
	kubernetesTokenFile := flag.String("kubernetes-token-file", serviceAccountDirectory+"/token", "File containing a Kubernetes bearer token.")
	flag.Parse()

	kubernetesHost := os.Getenv("KUBERNETES_SERVICE_HOST")
	kubernetesPort := os.Getenv("KUBERNETES_SERVICE_PORT_HTTPS")
	client, server, tokenFile, err := loadKubernetesConfig(
		kubernetesHost,
		kubernetesPort,
		*kubernetesTokenFile,
	)
	if err != nil {
		log.Fatalf("load kubernetes config: %v", err)
	}
	log.Printf("kubernetes api server url: %s", server)

	api := &podAPI{
		client:    client,
		server:    server,
		tokenFile: tokenFile,
	}
	mux := http.NewServeMux()
	mux.Handle(*metricsPath, metricsHandler(api))
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	})

	log.Printf("listening on %s", *listenAddress)
	if err := http.ListenAndServe(*listenAddress, requestLogger(mux)); err != nil {
		log.Fatalf("http server: %v", err)
	}
}

type responseRecorder struct {
	http.ResponseWriter
	status int
}

func (r *responseRecorder) WriteHeader(status int) {
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *responseRecorder) Write(body []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(body)
}

func requestLogger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		recorder := &responseRecorder{ResponseWriter: w}
		next.ServeHTTP(recorder, r)

		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		log.Printf(
			"method=%s path=%s status=%d duration=%s",
			r.Method,
			r.URL.Path,
			status,
			time.Since(start),
		)
	})
}

func metricsHandler(api *podAPI) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pods, err := api.List(r.Context())
		if err != nil {
			http.Error(w, "collect pod resources: "+err.Error(), http.StatusBadGateway)
			return
		}
		samples, err := collectPodMetrics(pods)
		if err != nil {
			http.Error(w, "collect pod resources: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte(renderMetrics(samples)))
	})
}

func loadKubernetesConfig(host, port, tokenFile string) (*http.Client, string, string, error) {
	if host == "" {
		return nil, "", "", fmt.Errorf("KUBERNETES_SERVICE_HOST is required")
	}
	if port == "" {
		return nil, "", "", fmt.Errorf("KUBERNETES_SERVICE_PORT_HTTPS is required")
	}

	server := "https://" + net.JoinHostPort(host, port)
	server = strings.TrimRight(server, "/")
	parsedServer, err := url.Parse(server)
	if err != nil || parsedServer.Host == "" || (parsedServer.Scheme != "http" && parsedServer.Scheme != "https") {
		return nil, "", "", fmt.Errorf("invalid kubernetes api server url %q", server)
	}

	if tokenFile == "" {
		tokenFile = serviceAccountDirectory + "/token"
	}
	tokenBytes, err := os.ReadFile(tokenFile)
	if err != nil {
		return nil, "", "", fmt.Errorf("read kubernetes token file: %w", err)
	}
	if strings.TrimSpace(string(tokenBytes)) == "" {
		return nil, "", "", fmt.Errorf("kubernetes token file %q is empty", tokenFile)
	}

	client := &http.Client{Timeout: 30 * time.Second}
	return client, server, tokenFile, nil
}
