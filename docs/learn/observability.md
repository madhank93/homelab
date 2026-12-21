# Seeing inside the cluster: metrics, logs and dashboards from first principles

How numbers and log lines leave every node, where they are stored, how Grafana shows them to two very different audiences, and why a logs volume once filled a worker disk.

The logs store in my homelab had a 30-day retention limit and still grew to 49 GiB. That volume keeps three Longhorn replicas on worker disks that every other volume shares, so it pushed `k8s-worker2` into DiskPressure and the kubelet started evicting pods ([`fe33708b`](https://github.com/madhank93/homelab/commit/fe33708b)). A retention limit that counts days says nothing about bytes. To see why that matters, and how the rest of the pipeline fits around it, start with what a signal actually is.

## First principles

### 1. Three kinds of signal

A system tells you about itself in three ways:

- **Metrics:** numbers sampled over time. "CPU seconds used by this pod", "requests served", "bytes free on this disk". Cheap to store, easy to graph and alert on, but they only answer questions you thought to ask when you chose what to count.
- **Logs:** lines of text, one per event. Expensive per byte, but they hold the detail: the error message, the request ID, the stack trace.
- **Traces:** the path of one request across services, with timings per hop.

This homelab collects metrics and logs. It has no tracing backend; nothing receives traces.

### 2. A metric is a name, a label set and a list of samples

One time series is a metric name plus a set of key/value labels. Every distinct combination of labels is a separate series:

```text
container_cpu_usage_seconds_total{namespace="grafana", pod="grafana-7c9f...", container="grafana"}
   t=1731400000  12.31
   t=1731400030  12.47
   t=1731400060  12.60
```

Labels are what make metrics queryable ("sum by namespace"). They are also what make them expensive: a label with many values, such as a pod name that changes on every rollout, multiplies the number of series. The count of series is called **cardinality**, and it, not the number of samples, is what drives memory use in a metrics store.

### 3. Pull vs push

There are two ways to get a sample from an app to a store.

**Pull (scrape):** the app serves its current values as text on an HTTP endpoint, usually `/metrics`, in the Prometheus exposition format. A scraper fetches that page on an interval (here, every 30 seconds) and stores each line as a sample. The scraper owns the schedule, and a failed scrape is itself a signal: the target is down.

**Push:** an agent sends samples to the store. Prometheus **remote write** is the common protocol: batches of series posted to an `/api/v1/write` endpoint. It suits agents that already hold the data, such as a collector reading the kubelet.

This cluster uses both. Apps are scraped; the OpenTelemetry agents push.

### 4. Telling the scraper what to scrape: ServiceMonitor

A scraper needs a list of targets, and in Kubernetes pods come and go. The Prometheus Operator solved this with a CRD, `ServiceMonitor`: "scrape every Service matching this label selector, on this named port, at this path". The operator watches ServiceMonitors and Endpoints and regenerates the scrape config as pods change.

So many Helm charts ship a ServiceMonitor that it became the de facto interface, even for stores that are not Prometheus. VictoriaMetrics' operator reads the same CRD and converts each ServiceMonitor into its own `VMServiceScrape`. A chart written for Prometheus works unchanged.

### 5. Where container logs come from

A container writes to stdout and stderr. The container runtime captures both streams and writes them to files on the node, under `/var/log/pods/<namespace>_<pod>_<uid>/<container>/`. `kubectl logs` reads those files through the kubelet.

Shipping logs therefore means running something on **every node** that tails those files, remembers how far it has read, attaches pod metadata, and sends the lines somewhere. That is a DaemonSet with a hostPath mount. The "remembers how far" part matters: without saved offsets, a restarted agent either re-sends everything it can see or skips what arrived while it was down.

### 6. The OpenTelemetry Collector: receivers, processors, exporters

The OpenTelemetry Collector is a generic pipe. Its config names three kinds of component and wires them into pipelines:

```text
receivers  ──>  processors  ──>  exporters
(filelog,       (memory_limiter,   (prometheusremotewrite,
 kubeletstats,   k8sattributes,     otlp_http)
 hostmetrics)    batch)
```

- A **receiver** gets data in: tail files, query the kubelet, read `/proc`, watch the Kubernetes API.
- A **processor** changes it in flight. `k8sattributes` looks up which pod a record came from and adds `k8s.namespace.name`, `k8s.pod.name` and labels. `memory_limiter` refuses data before the collector runs out of memory. `batch` groups records into fewer, larger requests.
- An **exporter** sends it out, in whatever protocol the store speaks.

The **contrib** distribution of the collector is the one that carries the Kubernetes receivers.

### 7. Alerting is a second loop on top of the store

An alert is a query evaluated on a schedule: "is `up == 0` for this job, for five minutes?". A rule evaluator runs those queries against the store. When one fires, it sends the alert to **Alertmanager**, which groups related alerts, deduplicates repeats, and routes each group to a **receiver** (email, a chat webhook, a pager). A receiver with no integrations configured is a black hole: alerts arrive, show in the UI, and go nowhere.

### 8. Two different "metrics" APIs

`kubectl top` and the Horizontal Pod Autoscaler do not query any metrics store. They read the Kubernetes **resource metrics API** (`metrics.k8s.io`), served by **Metrics Server**, which keeps only the latest CPU and memory reading per pod and node, fetched from each kubelet. It has no history. It is a separate component from the monitoring stack, and either can run without the other.

## How this homelab wires it

Six charts in two Go packages, all listed in the `apps` table of [`workloads/main.go`](../../workloads/main.go): `grafana`, `victoria-metrics`, `victoria-logs`, `opentelemetry`, `argocd-monitor` and `metrics-server`.

```text
 every node                                   victoria-metrics ns
 ┌────────────────────────────┐ remote write ┌────────────────────────────┐
 │ otel-agent (DaemonSet)     │ ───────────> │ VMSingle :8428             │
 │  filelog /var/log/pods     │              │   ^ scrape                 │
 │  kubeletstats, hostmetrics │              │ VMAgent ── ServiceMonitors │
 └──────────┬─────────────────┘              │ VMAlert ──> Alertmanager   │
            │ OTLP/HTTP                      └─────────────┬──────────────┘
            v                                              │ PromQL
 ┌────────────────────────────┐   LogsQL via Loki API      v
 │ VictoriaLogs :9428         │ <──────────────────── Grafana (grafana ns)
 └────────────────────────────┘                       org 1: metrics + logs
            ^ OTLP/HTTP                                org 2: metrics only
 ┌──────────┴─────────────────┐
 │ otel-gateway (Deployment)  │  k8s_cluster metrics, Kubernetes events as logs
 └────────────────────────────┘
```

Why VictoriaMetrics and VictoriaLogs instead of Prometheus and Loki is recorded as a decision: [VictoriaMetrics and VictoriaLogs](../src/content/docs/reference/decisions/victoria-stack.md). The short version is memory and disk on a small cluster whose Longhorn disks are shared by everything.

### Metrics: the victoria-metrics-k8s-stack chart

[`workloads/observability/victoria_metrics.go`](../../workloads/observability/victoria_metrics.go) deploys one chart that brings the VictoriaMetrics operator, **VMSingle** (one process that ingests, stores and answers queries), **VMAgent** (the scraper), **VMAlert** (the rule evaluator), Alertmanager, node-exporter and kube-state-metrics. The clustered variant is off:

```go
"vmsingle":  map[string]any{"enabled": true, "spec": /* 30d retention, 100Gi */},
"vmcluster": map[string]any{"enabled": false},
```

Details that each exist for a reason:

- **CRDs are included by hand.** `cdk8s.NewHelm` runs `helm template`, which never renders a chart's `crds/` directory. So the chart pulls the operator CRDs and the Prometheus `ServiceMonitor` and `PrometheusRule` CRDs with `cdk8s.NewInclude`, from URLs built from pins in [`config/versions.yaml`](../../config/versions.yaml). The operator pin must match the operator version in the stack chart's `Chart.lock`.
- **`fullnameOverride: vm-stack`.** The default release-derived name pushed the Alertmanager pod labels past Kubernetes' 63-byte limit. The override is why every Service is called `vmsingle-vm-stack`, `vmagent-vm-stack`, `vmalertmanager-vm-stack`.
- **`selectAllByDefault: true` on VMAgent.** It picks up every ServiceMonitor and PodMonitor in every namespace, so an app adds itself to monitoring just by shipping one. VMAgent also tolerates every taint, so it can run anywhere.
- **The operator's CRD cleanup hook is disabled.** cdk8s keeps `helm.sh/hook` annotations, and Argo CD would run that pre-delete hook on every sync and fail.
- **Default dashboards and rules are not rendered.** The chart's sync job, which Argo CD runs as a PostSync hook, fetches them from upstream and creates the ConfigMaps and `VMRule`s itself.
- **`kubeProxy` scraping is off**, because Cilium replaces kube-proxy.

The control-plane components (`kubelet`, `kubeApiServer`, `kubeEtcd`, `kubeScheduler`, `kubeControllerManager`, `coreDns`) are all enabled as scrape targets.

### Who ships a ServiceMonitor

Because VMAgent selects everything, scrape coverage is decided app by app:

| Source | Where |
|---|---|
| Argo CD components | [`workloads/observability/argocd_monitor.go`](../../workloads/observability/argocd_monitor.go) |
| OpenBao | [`workloads/secrets/openbao.go`](../../workloads/secrets/openbao.go), plus an inline `openbao` scrape job in `victoria_metrics.go` |
| AdGuard (with its own dashboard) | [`workloads/networking/adguard.go`](../../workloads/networking/adguard.go) |
| GPU (DCGM exporter) | [`workloads/hardware/nvidia_gpu_operator.go`](../../workloads/hardware/nvidia_gpu_operator.go) |
| Longhorn, Trivy, Falco, Kyverno | their charts in `workloads/storage/` and `workloads/security/` |

Argo CD is the odd one. Pulumi installs it ([`core/platform/argocd.go`](../../core/platform/argocd.go)), and that install leaves its components without metrics Services. `argocd_monitor.go` adds one Service per component (application controller on 8082, server on 8083, repo server on 8084, ApplicationSet controller on 8085) and a ServiceMonitor that selects each. The same chart also issues the Let's Encrypt certificate for `argocd-server`, which is unrelated to monitoring but lives there.

OpenBao answers `/v1/sys/metrics?format=prometheus` without a token because its server config sets `unauthenticated_metrics_access = true`. It has both a ServiceMonitor and the inline scrape job, so its series arrive under two job labels, `openbao` and `openbao-internal`.

### Alerting: wired, but silent

VMAlert evaluates the default rules and sends firing alerts to Alertmanager. Alertmanager's only receiver is called `blackhole`:

```go
"route":     map[string]any{"group_by": []string{"alertname", "namespace"}, /* ... */ "receiver": "blackhole"},
"receivers": []map[string]any{{"name": "blackhole"}},
```

So alerts are computed and visible at `alertmanager.<domain>`, and nobody is notified. Adding a real channel means adding a receiver with an integration in that file.

### Logs: two OpenTelemetry Collectors

[`workloads/observability/otel_collector.go`](../../workloads/observability/otel_collector.go) deploys the `opentelemetry-collector` chart twice, both with the contrib image:

| Release | Mode | Receivers | Sends |
|---|---|---|---|
| `otel-agent` | DaemonSet, tolerates every taint | `filelog` (`/var/log/pods`), `kubeletstats`, `hostmetrics` | logs → VictoriaLogs, metrics → VictoriaMetrics |
| `otel-gateway` | Deployment, 1 replica | `k8s_cluster`, `k8sobjects` (Kubernetes events) | metrics → VictoriaMetrics, events as logs → VictoriaLogs |

The split follows the data. Pod logs and kubelet stats exist on every node, so the agent runs on every node. Cluster-level state (deployment replica counts, Kubernetes events) exists once, in the API server; a DaemonSet would collect it seven times.

Both share one exporter block:

```go
"prometheusremotewrite": {"endpoint": vmInsertEndpoint,   // VMSingle :8428/api/v1/write
    "resource_to_telemetry_conversion": {"enabled": true}},
"otlp_http/logs":        {"endpoint": vlOtlpEndpoint},     // VictoriaLogs :9428/insert/opentelemetry
```

`resource_to_telemetry_conversion` turns resource attributes such as `k8s.pod.name` into metric labels; without it the metrics would arrive with no pod identity.

Three agent settings come from how Talos and the collector behave:

- **`kubeletstats` dials the node IP.** The chart's `kubeletMetrics` preset dials the kubelet by node name, which cluster DNS cannot resolve here. The receiver is overridden to `https://${env:K8S_NODE_IP}:10250`, with `insecure_skip_verify` because Talos kubelets serve self-signed certificates.
- **`file_storage` on a hostPath.** The `filelog` read offsets are kept in `/var/lib/otelcol` on the node, so a restarted agent resumes where it stopped instead of re-sending logs it already shipped (first principle 5).
- **The namespace is privileged.** `kit.Namespace(chart, namespace, true)` sets the Pod Security level for the hostPath volumes and hostPorts.

On the gateway, the `kubernetesEvents` preset also routes events through `k8sattributes`. Events carry no pod IP or UID, so that processor would drop every one of them; `"k8sattributes": {"passthrough": true}` lets them through.

Node metrics arrive twice, from different collectors: node-exporter (scraped by VMAgent) and the agent's `hostmetrics` receiver (pushed). They use different metric names, so dashboards built for one do not read the other. node-exporter series are told apart by `instance`; the `hostmetrics` receiver attaches no resource attributes of its own, so the agent's `resource/node` processor adds `k8s.node.name` (label `k8s_node_name`), without which every agent would write the same series.

### The stores and their limits

| Store | File | Retention | Volume |
|---|---|---|---|
| VMSingle | [`victoria_metrics.go`](../../workloads/observability/victoria_metrics.go) | `30d` | 100Gi Longhorn |
| VictoriaLogs | [`victoria_logs.go`](../../workloads/observability/victoria_logs.go) | `30d` and `retentionDiskSpaceUsage: 40` (GiB) | 100Gi Longhorn |

The in-cluster URLs are exported as Go constants, `observability.VictoriaMetricsURL` and `observability.VictoriaLogsURL`, so the collector and Grafana cannot disagree about a port. Both stores are LAN-only through `kit.Route`: `vmselect.<domain>` (which redirects `/` to `/vmui/`, VMSingle's UI path), `victorialogs.<domain>` and `alertmanager.<domain>`. None of them has authentication.

### Grafana: one instance, two audiences

[`workloads/monitoring/grafana.go`](../../workloads/monitoring/grafana.go) deploys Grafana. It is the one workload exposed to the internet: it is the only entry in `publicServices` in [`core/cloud/cloudflare.go`](../../core/cloud/cloudflare.go), with `SkipAuth: true` so Bifrost's ForwardAuth does not add a second login in front of Grafana's own. The public path is in [the packet journey](packet-journey.md).

Login is OIDC against Authentik (the flow is in [SSO and OIDC](sso-oidc.md)). The Grafana client is created in [`core/cloud/authentik.go`](../../core/cloud/authentik.go) with no `AccessGroup`, and any GitHub account can enroll in Authentik, so **anyone with a GitHub account can sign in**. Grafana therefore splits users into two organizations, and an org is a hard wall: its own datasources, its own dashboards.

| Org | ID | Who | Role | Datasources |
|---|---|---|---|---|
| Main | `1` | Authentik group `grafana-admins` | Admin | VictoriaMetrics, VictoriaLogs |
| Public | `2` | every other SSO user | Viewer | VictoriaMetrics only |

```go
"org_attribute_path":    "groups",
"org_mapping":           fmt.Sprintf("grafana-admins:1:Admin *:%d:Viewer", publicOrgID),
"role_attribute_path":   "contains(groups[*], 'grafana-admins') && 'Admin' || 'Viewer'",
"role_attribute_strict": true,
```

The `groups` claim comes from a scope mapping in `authentik.go` that returns the user's group names. Membership of `grafana-admins` is driven by the `grafana_admins` email list in [`config/config.yml`](../../config/config.yml); Pulumi looks up each email and warns, rather than failing, when that person has never logged in to Authentik. Logs stay out of the Public org deliberately: log lines carry internal hostnames, IPs and error detail that metrics do not.

The Public org's dashboards (Kubernetes global view and NVIDIA DCGM) are downloaded from grafana.com by the chart's init container through a file `dashboardProviders` entry. Everything else arrives through the **dashboard sidecar**: any ConfigMap in any namespace labelled `grafana_dashboard: "1"` becomes a dashboard in the main org. That is how AdGuard, Kyverno and the VictoriaMetrics defaults appear without touching `grafana.go`.

Grafana cannot create orgs from provisioning, and refuses to start while provisioning references one that does not exist. `just grafana-init` creates the Public org through the HTTP API and asserts it got ID 2, which is the `publicOrgID` constant.

#### Grafana's two secrets

Both live at `secret/grafana` in OpenBao and reach the pod through one `kit.SecretProviderClass`, using the two patterns from [the secrets guide](secrets.md):

- **`OAUTH_CLIENT_SECRET`** is mirrored into a Kubernetes Secret, `grafana-oauth-secret`, under the key `GF_AUTH_GENERIC_OAUTH_CLIENT_SECRET`. `envFromSecret` turns it into an environment variable, which Grafana reads over the ini value.
- **`ADMIN_PASSWORD`** stays a file at `/mnt/secrets/ADMIN_PASSWORD`. `GF_SECURITY_ADMIN_PASSWORD` is set to `$__file{/mnt/secrets/ADMIN_PASSWORD}`, which Grafana's own config provider expands. The distroless image has no `/run.sh`, so the older `GF_*__FILE` convention does nothing; that change is replayed in [the secrets guide](secrets.md). Setting the variable also stops the chart rendering a random admin Secret on every synth.

`just openbao-setup` seeds both: the client secret from SOPS, the admin password as a random value. The login form is disabled, so the local `admin` account is break-glass only, used through the HTTP API (as `just grafana-init` does) or after `grafana-cli admin reset-admin-password`. A `reloader.stakater.com/auto` annotation restarts Grafana when the mirrored Secret changes.

### Metrics Server

[`workloads/monitoring/metrics_server.go`](../../workloads/monitoring/metrics_server.go) runs in `kube-system` with two flags, both for Talos: `--kubelet-insecure-tls` (self-signed kubelet certificates) and `--kubelet-preferred-address-types=InternalIP` (node hostnames do not resolve in cluster DNS). Its control-plane toleration only lets it schedule there; it scrapes every kubelet either way. It feeds `kubectl top`, nothing else.

### Outside the cluster

Everything above lives inside the cluster it watches; if the cluster is down, so is the monitoring. Gatus on the Bifrost VPS ([`core/cloud/bifrost/gatus/config.yaml`](../../core/cloud/bifrost/gatus/config.yaml)) probes the health endpoints of Grafana, VMSingle, VictoriaLogs and Alertmanager, among others, from outside, on a public status page.

## The incidents, explained by the mechanism

### 1. Logs that filled a disk

- **Symptom:** `k8s-worker2` went into DiskPressure and the kubelet evicted pods.
- **Real cause:** VictoriaLogs had only `retentionPeriod: 30d`. Thirty days of every pod's logs reached 49 GiB. Longhorn thin-provisions, so a 100Gi volume only consumes what it has written, and the three replicas sat on worker disks that also hold the OS and every other volume ([Longhorn](longhorn.md) explains the capacity math). Time-based retention bounds age, not size.
- **Fix:** `retentionDiskSpaceUsage: 40`, a size cap that deletes the oldest data once the store passes 40 GiB, alongside the 30-day limit ([`fe33708b`](https://github.com/madhank93/homelab/commit/fe33708b)).
- **Prevention:** any store on a shared disk needs a byte limit, not just a time limit. VMSingle still has only `30d`; metrics grow far slower than logs, but the same reasoning applies.

### 2. Every dashboard query failed

- **Symptom:** Grafana dashboards returned 400/500 errors and OpenTelemetry metrics were missing.
- **Real cause:** both the Grafana datasource and the collector's remote-write endpoint pointed at port 8429. In VictoriaMetrics, 8428 is VMSingle's port; 8429 belongs to other components (it is VMAgent's default, and in a VMCluster setup it is `vminsert`'s). VMSingle listens on 8428 only ([`f7893085`](https://github.com/madhank93/homelab/commit/f7893085)).
- **Fix:** 8428 in both places. The URLs are now single Go constants in `victoria_metrics.go`, imported by Grafana and the collector, so one change covers both readers.

### 3. SSO worked on the LAN and failed from the internet

- **Symptom:** external users could not finish the Authentik login; LAN users could.
- **Real cause:** TLS ends before Grafana (at the Gateway on the LAN, at Bifrost's Traefik from the internet), so Grafana sees plain HTTP. Without `root_url`, it built the OAuth `redirect_uri` from the request scheme, `http://grafana...`, which does not match the `https://` URI registered in Authentik ([`b6adf543`](https://github.com/madhank93/homelab/commit/b6adf543)).
- **Fix:** `server.root_url: https://<grafana host>`, so the callback is always HTTPS.

### 4. "User sync failed" for an existing user

- **Symptom:** a user whose Authentik account had been recreated could no longer log in to Grafana.
- **Real cause:** Grafana links an OAuth login to a local user by the provider's subject (`sub`). A recreated account has a new subject, and Grafana refused to attach it to the existing user with the same email.
- **Fix:** `oauth_allow_insecure_email_lookup: true`, which links by email instead ([`61b87353`](https://github.com/madhank93/homelab/commit/61b87353)). It is "insecure" in general because a second identity provider could assert any email; here Authentik is the only one. The same commit moved the admin list into `grafana_admins` in config.

## Hands-on

All read-only. Replace `<domain>` with your own.

**1. Is the stack up?**

```bash
kubectl get vmsingle,vmagent,vmalert,vmalertmanager -n victoria-metrics
kubectl get pods -n opentelemetry -o wide
```

There should be one `otel-agent` pod per node, workers and control planes alike, and one `otel-gateway`.

**2. What is VMAgent scraping?**

```bash
kubectl get servicemonitors -A
kubectl get vmservicescrapes -A
kubectl port-forward -n victoria-metrics svc/vmagent-vm-stack 8429:8429
# then open http://localhost:8429/targets
```

Each ServiceMonitor should have a VMServiceScrape twin, made by the operator. `/targets` shows which are up and the last scrape error for the rest.

**3. Query the metrics store directly.**

```bash
curl -s https://vmselect.<domain>/api/v1/query --data-urlencode 'query=up == 0' | jq '.data.result[].metric'
```

Every series returned is a target that failed its last scrape.

**4. Query the logs store directly.** VictoriaLogs speaks LogsQL on `/select/logsql/query`:

```bash
curl -s https://victorialogs.<domain>/select/logsql/query \
  --data-urlencode 'query=_time:5m "k8s.namespace.name":argocd' | head -5
```

Each line is one JSON log record, with the pod attributes `k8sattributes` added.

**5. What is firing, and where does it go?**

```bash
curl -s https://alertmanager.<domain>/api/v2/alerts | jq -r '.[].labels.alertname' | sort | uniq -c
```

With the `blackhole` receiver, this list is the only place those alerts appear.

**6. The resource metrics API.**

```bash
kubectl top nodes
kubectl get apiservice v1beta1.metrics.k8s.io
```

This works with the whole monitoring stack down, and fails with only Metrics Server down.

## Takeaways

- Metrics are pulled (ServiceMonitor → VMAgent), node data and logs are pushed (OpenTelemetry → remote write and OTLP). With `selectAllByDefault`, shipping a ServiceMonitor is all an app does to be monitored.
- One OpenTelemetry release per scope: a DaemonSet for what exists on every node, a single Deployment for what exists once in the API server.
- Retention needs a size limit as well as an age limit when the volume shares disks with everything else.
- Grafana is public to any GitHub account, so orgs, not logins, are the access boundary: admins get logs, everyone else gets metrics.
- Alerts are evaluated but not delivered until Alertmanager gets a real receiver.

---

**More in this series:** see [the index](README.md).

- [The life of one request: from a browser on the internet to a pod in my living room](packet-journey.md)
- [Cilium and NetBird in the homelab — from first principles](cilium-and-netbird.md)
- [Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles](secrets.md)
- [Distributed block storage under pressure: Longhorn from first principles](longhorn.md)
- [From PCIe to a CUDA kernel: a GPU in Kubernetes from first principles](gpu.md)
- [Desired vs live: GitOps reconciliation from first principles](gitops.md)
- [Go that prints YAML: the workloads code from first principles](cdk8s.md)
- **Seeing inside the cluster: metrics, logs and dashboards from first principles** (this guide)
- [One wildcard certificate: TLS, ACME DNS-01 and Gateway API from first principles](tls.md)
- [An OS with no shell: Talos Linux from first principles](talos.md)
- [One login for everything: OIDC and Authentik from first principles](sso-oidc.md)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
