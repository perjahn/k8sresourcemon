# k8sresourcemon

A small Go service that calls the Kubernetes http api and exposes container resource requests and limits as Prometheus metrics. It doesn't use any bloated 3rd party libraries, only the Go standard library.

## Metrics

- `k8s_pod_container_resource_requests`
- `k8s_pod_container_resource_limits`

Both metrics use these labels:

- `namespace`
- `pod`
- `status` (the pod phase in lowercase, for example `running`)
- `container`
- `resource` (for example `cpu` or `memory`)

Cpu values are in cores and memory values are in bytes. Other Kubernetes
resource quantities are exported in their native quantity value.

The service also exposes `/healthz`. Every incoming http request is logged
with its method, path, response status, and duration.

## Run locally

Inside a cluster, the service automatically reads the projected
service-account token:

```sh
go run . -listen-address=:8080
```

For a local Kubernetes api server, set the standard Kubernetes https
variables:

```sh
KUBERNETES_SERVICE_HOST=127.0.0.1 \
KUBERNETES_SERVICE_PORT_HTTPS=6443 \
go run .
```

Use `-kubernetes-token-file` to override the default authentication, it defaults to
`/var/run/secrets/kubernetes.io/serviceaccount/token`. A valid tls certificate
for the Kubernetes api server must be present in the operating system's trust store.

The service reads the token file before every Kubernetes api request, allowing
projected service-account token rotation without restarting the process.

## Environment variables

| Variable | Default | Description |
| --- | --- | --- |
| `KUBERNETES_SERVICE_HOST` | Empty | Kubernetes api server host. Required. |
| `KUBERNETES_SERVICE_PORT_HTTPS` | Empty | Kubernetes api server https port. Required. |

The service constructs the https api server url from these two variables.

## Build and deploy

```sh
docker build -t k8sresourcemon:latest .
kubectl apply -f deployment.yaml
```

The included rbac grants only permission to list pods across the cluster.
The deployment mounts the namespace's `kube-root-ca.crt` ConfigMap into the
container's os certificate directory.
The manifest also includes a Prometheus Operator `ServiceMonitor` that scrapes
the service's `/metrics` endpoint every 60 seconds.
