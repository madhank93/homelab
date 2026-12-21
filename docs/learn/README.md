# Learn the homelab from first principles

Long-form guides that start from a real failure in this homelab, build the
mechanism up from the lowest layer, then show the exact code in this repo that
implements it. Each guide stands alone; read the packet journey first for the
map that ties the others together.

| Guide | What it explains |
|---|---|
| [The life of one request](packet-journey.md) | Every hop from a browser on the internet to a pod: DNS, Traefik, WireGuard, NAT, Cilium, Envoy |
| [Cilium and NetBird](cilium-and-netbird.md) | CNI, eBPF, L2 announcements, the Gateway, and the NetBird routing peer |
| [Secrets](secrets.md) | SOPS and age for bootstrap values, OpenBao, Kubernetes auth, the Secrets Store CSI driver |
| [Longhorn](longhorn.md) | Block devices, iSCSI, replicas, RWO attach, overprovisioning |
| [GPU](gpu.md) | PCIe passthrough, Talos extensions, runtime class, device plugin, time-slicing, taints |
| [GitOps](gitops.md) | CDK8s synth, the manifests branch, Argo CD diffing and server-side apply |
| [Workloads code](cdk8s.md) | How `workloads/` is structured: the apps table, kit helpers, Helm vs typed vs raw objects, policy tests, adding an app |
| [Observability](observability.md) | Metrics, logs and alerts: VictoriaMetrics, VictoriaLogs, OpenTelemetry collectors, Grafana, Gatus |
| [TLS](tls.md) | ACME DNS-01, cert-manager, the wildcard certificate, Gateway API listeners |
| [Talos](talos.md) | API-managed immutable OS, machine config patches, extensions, upgrades |
| [SSO and OIDC](sso-oidc.md) | The authorization code flow, Authentik, per-app integrations, ForwardAuth |
| [DNS](dns.md) | Recursive vs authoritative DNS, split horizon, AdGuard, CoreDNS and Talos host DNS |
| [Control-plane HA](control-plane-ha.md) | etcd quorum, the Talos VIP, leases, informers and stale watches |
| [Bifrost and Cloudflare](bifrost.md) | Provisioning the Hetzner VPS with cloud-init and bootstrap, getting secrets there without git, public vs LAN DNS records |
| [Incident replays](incident-replays.md) | Five outages, each traced to the mechanism behind it |

These guides describe the cluster at the time they were written; the code they
link to is the source of truth when the two disagree.
