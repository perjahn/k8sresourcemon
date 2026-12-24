package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

const (
	requestMetricName = "k8s_pod_container_resource_requests"
	limitMetricName   = "k8s_pod_container_resource_limits"
)

type podAPI struct {
	client    *http.Client
	server    string
	tokenFile string
}

type podList struct {
	Metadata struct {
		Continue string `json:"continue"`
	} `json:"metadata"`
	Items []pod `json:"items"`
}

type pod struct {
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
	Status struct {
		Phase string `json:"phase"`
	} `json:"status"`
	Spec struct {
		Containers     []container `json:"containers"`
		InitContainers []container `json:"initContainers"`
	} `json:"spec"`
}

type container struct {
	Name      string `json:"name"`
	Resources struct {
		Requests map[string]string `json:"requests"`
		Limits   map[string]string `json:"limits"`
	} `json:"resources"`
}

type metricSample struct {
	name      string
	namespace string
	pod       string
	status    string
	container string
	resource  string
	value     float64
}

func (a *podAPI) List(ctx context.Context) ([]pod, error) {
	var pods []pod
	continueToken := ""

	for {
		query := url.Values{"limit": {"500"}}
		if continueToken != "" {
			query.Set("continue", continueToken)
		}
		endpoint := a.server + "/api/v1/pods?" + query.Encode()

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return nil, fmt.Errorf("create pod request: %w", err)
		}
		req.Header.Set("Accept", "application/json")
		token, err := a.currentToken()
		if err != nil {
			return nil, err
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}

		resp, err := a.client.Do(req)
		if err != nil {
			return nil, fmt.Errorf("request pods: %w", err)
		}

		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			if readErr != nil {
				return nil, fmt.Errorf("read kubernetes api error response: %w", readErr)
			}
			return nil, fmt.Errorf("kubernetes api returned %s: %s", resp.Status, strings.TrimSpace(string(body)))
		}

		var page podList
		err = json.NewDecoder(resp.Body).Decode(&page)
		closeErr := resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("decode pods response: %w", err)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close pods response: %w", closeErr)
		}

		pods = append(pods, page.Items...)
		continueToken = page.Metadata.Continue
		if continueToken == "" {
			break
		}
	}

	return pods, nil
}

func (a *podAPI) currentToken() (string, error) {
	tokenBytes, err := os.ReadFile(a.tokenFile)
	if err != nil {
		return "", fmt.Errorf("read kubernetes token file: %w", err)
	}
	token := strings.TrimSpace(string(tokenBytes))
	if token == "" {
		return "", fmt.Errorf("kubernetes token file %q is empty", a.tokenFile)
	}
	return token, nil
}

func collectPodMetrics(pods []pod) ([]metricSample, error) {
	var samples []metricSample
	for i := range pods {
		p := &pods[i]
		status := strings.ToLower(p.Status.Phase)
		if status == "" {
			status = "unknown"
		}

		containers := append(p.Spec.Containers, p.Spec.InitContainers...)
		for j := range containers {
			container := &containers[j]
			requests, err := collectResources(
				requestMetricName,
				p.Metadata.Namespace,
				p.Metadata.Name,
				status,
				container.Name,
				container.Resources.Requests,
			)
			if err != nil {
				return nil, err
			}
			limits, err := collectResources(
				limitMetricName,
				p.Metadata.Namespace,
				p.Metadata.Name,
				status,
				container.Name,
				container.Resources.Limits,
			)
			if err != nil {
				return nil, err
			}
			samples = append(samples, requests...)
			samples = append(samples, limits...)
		}
	}

	sort.Slice(samples, func(i, j int) bool {
		a, b := &samples[i], &samples[j]
		if a.name != b.name {
			return a.name < b.name
		}
		if a.namespace != b.namespace {
			return a.namespace < b.namespace
		}
		if a.pod != b.pod {
			return a.pod < b.pod
		}
		if a.status != b.status {
			return a.status < b.status
		}
		if a.container != b.container {
			return a.container < b.container
		}
		return a.resource < b.resource
	})

	return samples, nil
}

func collectResources(name, namespace, podName, status, containerName string, resources map[string]string) ([]metricSample, error) {
	samples := make([]metricSample, 0, len(resources))
	for resourceName, quantity := range resources {
		value, err := parseQuantity(quantity)
		if err != nil {
			return nil, fmt.Errorf(
				"parse %s quantity %q for pod %s/%s container %s: %w",
				resourceName,
				quantity,
				namespace,
				podName,
				containerName,
				err,
			)
		}
		samples = append(samples, metricSample{
			name:      name,
			namespace: namespace,
			pod:       podName,
			status:    status,
			container: containerName,
			resource:  resourceName,
			value:     value,
		})
	}
	return samples, nil
}

var quantityPattern = regexp.MustCompile(
	`^([+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+))([eE][+-]?[0-9]+|[numkKMGTPE]|[KMGTPE]i)?$`,
)

func parseQuantity(quantity string) (float64, error) {
	matches := quantityPattern.FindStringSubmatch(strings.TrimSpace(quantity))
	if matches == nil {
		return 0, fmt.Errorf("invalid kubernetes quantity")
	}

	number, err := strconv.ParseFloat(matches[1], 64)
	if err != nil {
		return 0, err
	}
	suffix := matches[2]
	if suffix == "" {
		return number, nil
	}
	if suffix[0] == 'e' || suffix[0] == 'E' {
		number, err = strconv.ParseFloat(matches[1]+suffix, 64)
		if err != nil {
			return 0, err
		}
		return number, nil
	}

	factors := map[string]float64{
		"n": 1e-9, "u": 1e-6, "m": 1e-3,
		"k": 1e3, "K": 1e3, "M": 1e6, "G": 1e9,
		"T": 1e12, "P": 1e15, "E": 1e18,
		"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30,
		"Ti": 1 << 40, "Pi": 1 << 50, "Ei": 1 << 60,
	}
	factor, ok := factors[suffix]
	if !ok {
		return 0, fmt.Errorf("unsupported suffix %q", suffix)
	}
	return number * factor, nil
}

func renderMetrics(samples []metricSample) string {
	var builder strings.Builder
	builder.WriteString("# HELP " + requestMetricName + " requested kubernetes resources by pod container.\n")
	builder.WriteString("# TYPE " + requestMetricName + " gauge\n")
	builder.WriteString("# HELP " + limitMetricName + " kubernetes resource limits by pod container.\n")
	builder.WriteString("# TYPE " + limitMetricName + " gauge\n")

	for i := range samples {
		sample := &samples[i]
		builder.WriteString(sample.name)
		builder.WriteString("{namespace=\"")
		builder.WriteString(escapeLabel(sample.namespace))
		builder.WriteString("\",pod=\"")
		builder.WriteString(escapeLabel(sample.pod))
		builder.WriteString("\",status=\"")
		builder.WriteString(escapeLabel(sample.status))
		builder.WriteString("\",container=\"")
		builder.WriteString(escapeLabel(sample.container))
		builder.WriteString("\",resource=\"")
		builder.WriteString(escapeLabel(sample.resource))
		builder.WriteString("\"} ")
		builder.WriteString(strconv.FormatFloat(sample.value, 'g', -1, 64))
		builder.WriteByte('\n')
	}
	return builder.String()
}

func escapeLabel(value string) string {
	value = strings.ReplaceAll(value, `\`, `\\`)
	value = strings.ReplaceAll(value, "\n", `\n`)
	return strings.ReplaceAll(value, `"`, `\"`)
}
