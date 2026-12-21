---
title: Software inventory
description: Every pinned version in the homelab and the file that pins it. The only page that states versions.
sidebar:
  order: 2
---

Every version below is pinned in code; there are no floating tags. When a number here disagrees with the cluster, the code wins and the cluster is drifting.

This is the only page that carries version numbers. `just docs-check` re-reads every row, greps the file in the last column, and fails if the number is gone. Most Go code reads its pins from [`config/versions.yaml`](src:config/versions.yaml), which the check also accepts.

## Infrastructure

| Software | Version | Managed by | Pinned in |
|---|---|---|---|
| Talos Linux | v1.14.8 | Pulumi | [`versions.yaml`](src:config/versions.yaml) |
| Kubernetes | 1.36.8 | Talos machine config | [`versions.yaml`](src:config/versions.yaml) |
| Kubernetes API types | 1.36.0 | CDK8s | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |

Kubernetes is pinned separately from Talos, which would otherwise default to a newer minor than Cilium supports; `just talos-upgrade-k8s` rolls it out — see [Talos upgrades](/operate/upgrades/talos/). The CDK8s API types must stay on the cluster's minor. The NVIDIA driver comes from the Talos `-production` system extensions and moves with the Talos release.

## Bifrost (Hetzner VPS)

| Software | Version | Pinned in |
|---|---|---|
| Traefik | v3.8.3 | [`core/cloud/bifrost/docker-compose.yml`](src:core/cloud/bifrost/docker-compose.yml) |
| NetBird (server, agent, proxy) | 0.85.2 | same |
| NetBird dashboard | v2.103.1 | same |
| Authentik | 2026.11.1 | same |
| PostgreSQL (Authentik) | 16.16-alpine | same |
| Gatus (uptime) | v5.38.0 | same |
| Authentik Pulumi provider (Terraform `goauthentik/authentik`) | 2026.11.0 | [`core/Pulumi.yaml`](src:core/Pulumi.yaml) |
| Pulumi `terraform-provider` bridge | 1.5.1 | same |

## Platform

Installed by Pulumi with `just core platform up`, not GitOps: these bootstrap the cluster that runs everything else.

| Software | Version | Pinned in |
|---|---|---|
| Cilium | 1.20.6 | [`core/platform/cilium.go`](src:core/platform/cilium.go) |
| Gateway API CRDs | v1.6.3 | [`core/platform/manifests/gateway-api-v1.6.3-experimental-install.yaml`](src:core/platform/manifests/gateway-api-v1.6.3-experimental-install.yaml) |
| Argo CD (chart) | 10.20.12 | [`core/platform/argocd.go`](src:core/platform/argocd.go) |
| Argo CD (image) | v3.6.7 | same — runs ahead of the chart, see [Argo CD upgrades](/operate/upgrades/argocd/) |
| cert-manager | v1.22.0 | [`core/platform/cert_manager.go`](src:core/platform/cert_manager.go) |

The Gateway API CRDs are vendored rather than fetched on every apply — see [Cilium](/platform/cilium/).

## Workloads

Synthesized by CDK8s and delivered by Argo CD. Charts with a generated typed package are pinned in [`cdk8s.yaml`](src:workloads/cdk8s.yaml); the rest are read from `config/versions.yaml` at their call site.

### Storage and databases

| Software | Chart | Pinned in |
|---|---|---|
| Longhorn | 1.13.1 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| CloudNativePG | 0.30.0 | [`workloads/databases/cnpg.go`](src:workloads/databases/cnpg.go) |
| PostgreSQL (n8n-pg operand) | 18.7-system-trixie | [`versions.yaml`](src:config/versions.yaml) |

### Secrets

| Software | Version | Pinned in |
|---|---|---|
| OpenBao (chart) | 0.30.4 | [`workloads/secrets/openbao.go`](src:workloads/secrets/openbao.go) |
| OpenBao (image) | 2.6.6 | same — server, CSI agent and unseal sidecar; held on 2.6.x for the `file` storage backend |
| Secrets Store CSI Driver | 1.6.2 | [`workloads/secrets/csi_driver.go`](src:workloads/secrets/csi_driver.go) |
| pause (`secret-sync` pods) | 3.10 | [`workloads/kit/kit.go`](src:workloads/kit/kit.go) |

### Observability

| Software | Chart | Pinned in |
|---|---|---|
| VictoriaMetrics k8s-stack | 0.101.0 | [`workloads/observability/victoria_metrics.go`](src:workloads/observability/victoria_metrics.go) |
| VictoriaMetrics operator CRDs | 0.69.0 | same |
| kube-prometheus-stack CRDs | 96.9.1 | same |
| VictoriaLogs | 0.13.15 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| Grafana | 15.5.0 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| Grafana (image) | 13.4.0-distroless | [`versions.yaml`](src:config/versions.yaml) |
| OpenTelemetry Collector | 0.185.0 | [`workloads/observability/otel_collector.go`](src:workloads/observability/otel_collector.go) |
| OpenTelemetry Collector (image) | 0.167.0 | same |
| Metrics Server | 3.14.0 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |

VMAlertmanager ships inside the VictoriaMetrics k8s-stack chart and has no separate pin.

### Security

| Software | Chart | Pinned in |
|---|---|---|
| Falco | 9.2.2 | [`workloads/security/falco.go`](src:workloads/security/falco.go) |
| Kyverno | 3.10.0 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| Trivy Operator (chart) | 0.39.0 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| Trivy Operator (CRD bundle) | 0.39.0 | [`workloads/security/trivy.go`](src:workloads/security/trivy.go) |

Trivy has two pins: the chart comes from the typed package, while the CRD bundle is downloaded by URL from the release named in `config/versions.yaml`. Bump both together.

### Applications

| Software | Version | Pinned in |
|---|---|---|
| Harbor | 1.20.0 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| Headlamp | 0.46.0 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| Homepage | v2.10.0 | [`config/versions.yaml`](src:config/versions.yaml) |
| n8n (chart) | 2.1.1 | [`workloads/automation/n8n.go`](src:workloads/automation/n8n.go) |
| n8n (image) | 2.50.17 | same |
| Reloader | 2.2.21 | [`workloads/support/reloader.go`](src:workloads/support/reloader.go) |
| Descheduler | 0.37.0 | [`workloads/support/descheduler.go`](src:workloads/support/descheduler.go) |
| AdGuard Home | v1.0.3 | [`config/versions.yaml`](src:config/versions.yaml) |
| AdGuard exporter | v1.2.3 | same |
| NetBird peer | 0.85.2 | [`workloads/networking/netbird_peer.go`](src:workloads/networking/netbird_peer.go) |
| Kubeflow | 26.10.0 | [`workloads/ai/kubeflow/kustomization.yaml`](src:workloads/ai/kubeflow/kustomization.yaml) |
| notebook-gateway-controller | v1 | [`workloads/ai/notebook_gateway_controller.go`](src:workloads/ai/notebook_gateway_controller.go) |

### AI and GPU

| Software | Version | Pinned in |
|---|---|---|
| Ollama (chart) | 1.98.0 | [`cdk8s.yaml`](src:workloads/cdk8s.yaml) |
| NVIDIA Device Plugin | 0.20.2 | [`workloads/hardware/nvidia_gpu_operator.go`](src:workloads/hardware/nvidia_gpu_operator.go) |
| DCGM Exporter | 4.10.0 | same |
| ComfyUI | cu130-megapak-pt211-20261215 | [`workloads/ai/comfyui.go`](src:workloads/ai/comfyui.go) |
| Open WebUI | v0.14.3 | [`config/versions.yaml`](src:config/versions.yaml) |

Ollama's image tag is unset so it tracks the chart's appVersion; the chart is the pin. ComfyUI's tag encodes its CUDA line: the card is Blackwell (sm_120) and needs CUDA 12.8 or newer.

### Gaming

| Software | Version | Pinned in |
|---|---|---|
| Counter-Strike 2 server | 5.0.1 | [`config/versions.yaml`](src:config/versions.yaml) |

## Checking for updates

`helm search repo` compares chart versions, and a chart can lag the software it ships, so check the APP column too — Argo CD 3.5.6 was released while chart 10.10.5 still pinned 3.5.5.

```bash frame="terminal"
helm repo update
helm search repo <repo>/<chart> --versions | head -3   # CHART and APP columns
```

Run `just docs-check` after any bump. The upgrade procedure is in [Upgrades](/operate/upgrades/).
