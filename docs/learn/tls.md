# One wildcard certificate: TLS, ACME DNS-01 and Gateway API from first principles

How a single Let's Encrypt wildcard certificate is issued over DNS-01, served by a Cilium Gateway, and how two owners of one copy burned the rate limit.

Every `https://*.madhan.app` URL in my homelab started resetting the connection. The strange part was that `http://` to the same hostnames, through the same Gateway, still returned 200. It looked like a routing fault. It was not: cert-manager had re-issued one certificate 72 times, Let's Encrypt had stopped answering with anything but `429 rateLimited`, and the Gateway's HTTPS listener had nothing to present.

To see why, it helps to build the whole thing up from the bottom: what TLS proves, who vouches for a certificate, how ACME gets one issued automatically, and how a Kubernetes Gateway finally hands it to a browser.

## What a TLS handshake proves

When a browser connects to `grafana.madhan.app:443`, TLS has to answer two questions before any HTTP is exchanged:

1. **Is the other end really `grafana.madhan.app`?** (authentication)
2. **Can we agree on keys nobody on the path can read?** (confidentiality)

The second one is solved by key exchange (ephemeral Diffie-Hellman in TLS 1.3). Two parties can agree on a shared secret in front of an eavesdropper. But key exchange alone is useless against a machine in the middle: an attacker can do a perfectly good key exchange with you while pretending to be the server.

So the server also sends a **certificate**: a document binding a public key to one or more names (the Subject Alternative Names, or SANs). During the handshake the server signs the transcript with the matching private key. That signature proves the server holds the private key. The certificate claims that key belongs to `grafana.madhan.app`.

Which raises the next question: why believe the certificate?

## The chain of trust

A certificate is signed by a Certificate Authority (CA). The browser does not know my homelab, but it ships with a small set of root CA certificates it trusts. Verification walks a chain:

```text
  Root CA (in the browser/OS trust store, self-signed)
     |  signs
     v
  Intermediate CA (sent by the server alongside the leaf)
     |  signs
     v
  Leaf certificate:  SAN = madhan.app, *.madhan.app
                     public key = the Gateway's key
```

The browser checks each signature up to a root it already trusts, checks the validity dates, and checks that the requested hostname matches a SAN. `*.madhan.app` matches exactly one label, so it covers `grafana.madhan.app` but neither `madhan.app` itself (hence the second SAN) nor `a.b.madhan.app`.

That leaves the CA's real job. Before it signs, it must convince itself that whoever asks for a certificate for `madhan.app` actually controls `madhan.app`. Doing that by hand, every 90 days, for every name, is why the next layer exists.

## ACME: domain validation as a protocol

ACME (RFC 8555) is the protocol Let's Encrypt speaks. It turns "prove you control this domain" into a sequence of HTTP API calls a program can drive:

```text
 client (cert-manager)                         ACME server (Let's Encrypt)
   |                                                 |
   |-- 1. new account (account key pair) ----------->|
   |-- 2. new order: [madhan.app, *.madhan.app] ---->|
   |<-------- order + one authorization per name ----|
   |                                                 |
   |   3. each authorization offers challenges:      |
   |      http-01, dns-01 (tls-alpn-01)              |
   |-- 4. "challenge ready" ------------------------>|
   |                           server checks the proof
   |<-------------------------- authorization valid -|
   |                                                 |
   |-- 5. finalize: CSR (new key's public half) ---->|
   |<--------------------- certificate chain (PEM) --|
```

- **Account**: a key pair that signs every request. The account is how Let's Encrypt knows the same client is asking.
- **Order**: "I want one certificate for this exact set of identifiers."
- **Authorization**: per identifier, the server wants proof of control.
- **Challenge**: the concrete proof. The server gives a token; the client publishes a value derived from the token and the account key somewhere only a domain owner could.
- **Finalize**: once every authorization is valid, the client sends a Certificate Signing Request and gets the signed chain back.

The interesting choice is step 3.

## HTTP-01 vs DNS-01, and why a LAN domain needs DNS-01

**HTTP-01** asks you to serve the value at `http://<name>/.well-known/acme-challenge/<token>`. Let's Encrypt fetches it from the public internet on port 80. Simple, but it has two hard limits:

1. Let's Encrypt does not issue wildcard certificates through HTTP-01. A wildcard requires DNS-01.
2. The validation servers must reach port 80 on the name. In my homelab, `*.madhan.app` resolves to `192.168.1.220`, a private LAN address. No server on the internet can fetch anything from it.

**DNS-01** asks you to publish a TXT record at `_acme-challenge.<name>`. Let's Encrypt queries public DNS for it. The cluster never needs to be reachable; it only needs permission to write a TXT record in the zone. My zone is on Cloudflare, so that permission is a Cloudflare API token; cert-manager's Cloudflare solver docs ask for Zone:Read and DNS:Edit.

So: a wildcard on a LAN-only domain is only possible with DNS-01. And because one wildcard covers every service, I need exactly one certificate for the whole cluster.

## cert-manager: ACME as Kubernetes objects

cert-manager runs that ACME conversation as a controller. Each protocol step becomes a Kubernetes object, which is what makes it debuggable:

```text
ClusterIssuer  letsencrypt-prod          "how to get certs": ACME server, account key, solver
     ^
     | issuerRef
Certificate    kube-system/wildcard-madhan-app   desired state: names + target Secret
     |
     | creates (one per issuance, numbered by revision)
     v
CertificateRequest  wildcard-madhan-app-<rev>    a CSR handed to the issuer
     |
     v
Order          (ACME order)                       one per CertificateRequest
     |
     v
Challenge      (one per authorization)            solver writes/removes the TXT record
     |
     v
Secret         kube-system/wildcard-madhan-app-tls   tls.crt + tls.key
```

The `Certificate` is the only one I write. cert-manager creates the rest, and each new issuance bumps the Certificate's `revision`. Remember that counter; it is the smoking gun later.

### How this homelab wires it

cert-manager, the issuers and the wildcard live in the Pulumi `platform` stack, in [`core/platform/cert_manager.go`](../../core/platform/cert_manager.go). The ClusterIssuer, trimmed:

```go
"acme": map[string]any{
    "server": "https://acme-v02.api.letsencrypt.org/directory",
    "email":  config.C.ACMEEmail,
    "privateKeySecretRef": map[string]any{"name": "letsencrypt-prod-key"},
    "solvers": []map[string]any{{
        "dns01": map[string]any{
            "cloudflare": map[string]any{
                "apiTokenSecretRef": map[string]any{
                    "name": "cloudflare-api-token",
                    "key":  "CLOUDFLARE_API_TOKEN",
                },
            },
        },
        "selector": map[string]any{"dnsZones": []string{config.C.Domain}},
    }},
},
```

`letsencrypt-prod-key` is the ACME account key; cert-manager generates it on first use. `cloudflare-api-token` is the only input that cannot come from code. It is a **bootstrap secret**: cert-manager needs it before OpenBao (where every other runtime secret lives) is necessarily up, so it is created from SOPS by `just create-secrets` ([`scripts/create-bootstrap-secrets.sh`](../../scripts/create-bootstrap-secrets.sh)). That script annotates it `argocd.argoproj.io/sync-options: Prune=false` so Argo CD never deletes it. Its value never appears in git; nothing issues until it exists.

Then the one Certificate:

```go
// The Gateway's HTTPS listener references this Secret in kube-system.
"spec": map[string]any{
    "secretName": "wildcard-madhan-app-tls",
    "issuerRef":  map[string]any{"name": "letsencrypt-prod", "kind": "ClusterIssuer"},
    "dnsNames":   []string{config.C.Domain, "*." + config.C.Domain},
},
```

`config.C.Domain` is `madhan.app` from [`config/config.yml`](../../config/config.yml). Two SANs, one identifier set, one certificate.

## Gateway API: where the certificate is used

A certificate sitting in a Secret does nothing. Something has to terminate TLS with it. In this cluster that is a Gateway API `Gateway`, implemented by Cilium (which runs Envoy under the hood). Gateway API splits responsibility:

- **GatewayClass** `cilium`: which controller implements it.
- **Gateway**: the listeners (ports, protocols, TLS). Owned by the platform.
- **HTTPRoute**: hostnames and backends. Owned by each app.

The shared Gateway is made in [`core/platform/cilium.go`](../../core/platform/cilium.go) (`InstallGateway`), named `homelab-gateway` in `kube-system`:

```go
"listeners": []map[string]any{
    {"name": "http", "protocol": "HTTP", "port": 80,
     "allowedRoutes": map[string]any{"namespaces": map[string]any{"from": "All"}}},
    {"name": "https", "protocol": "HTTPS", "port": 443,
     "allowedRoutes": map[string]any{"namespaces": map[string]any{"from": "All"}},
     "tls": map[string]any{
         "mode": "Terminate",
         "certificateRefs": []map[string]any{
             {"name": "wildcard-madhan-app-tls", "namespace": "kube-system"},
         },
     }},
},
```

Two listeners, one LoadBalancer IP (`192.168.1.220`). The HTTPS listener terminates TLS with the wildcard Secret. The Gateway sits in the same namespace as the Secret, so no ReferenceGrant is needed.

Apps never touch TLS. In the CDK8s workloads, every route goes through the `kit.Route` helper in [`workloads/kit/kit.go`](../../workloads/kit/kit.go):

```go
// Route exposes svc:port at <sub>.<domain> through the shared Gateway.
func Route(scope constructs.Construct, name, sub, svc string, port int) {
    RouteRules(scope, name, sub, []map[string]any{{
        "matches":     []map[string]any{{"path": map[string]any{"type": "PathPrefix", "value": "/"}}},
        "backendRefs": []map[string]any{Backend(svc, port)},
    }})
}
```

`RouteRules` sets `parentRefs` to `homelab-gateway` with no `sectionName`, so each HTTPRoute attaches to both listeners. A call like `kit.Route(chart, "openbao", "openbao", "openbao", 8200)` is all it takes for `openbao.madhan.app` to work on HTTP and HTTPS, with the wildcard covering it automatically. Adding a service never adds a certificate.

## The last hop: cilium-secrets

There is one more layer, and it is where the incident lived. Cilium's Envoy does not read Secrets from arbitrary namespaces. It gets certificates over SDS (Envoy's secret discovery service) and Cilium only serves Secrets from one dedicated namespace, `cilium-secrets`. So the wildcard in `kube-system` has to be copied there:

```text
Let's Encrypt  <-- DNS-01 (TXT via Cloudflare API) --  cert-manager
                                                          |
                                                          v
                                   kube-system/wildcard-madhan-app-tls
                                                          |
                                     Cilium operator: secretsNamespace.sync
                                                          v
                                   cilium-secrets/<mirrored copy>
                                                          |
                                                    SDS   v
                                     Envoy :443  (homelab-gateway, 192.168.1.220)
                                                          |
                                                          v
                                     HTTPRoute (Host match) -> Service -> Pod
```

Cilium does the copy itself when `gatewayAPI.secretsNamespace.sync` is on. In the Helm values in `cilium.go` today:

```go
"gatewayAPI": pulumi.Map{
    "enabled": pulumi.Bool(true),
    "secretsNamespace": pulumi.Map{
        // Cilium must own the copy of the Gateway TLS secret in cilium-secrets:
        // a second owner (cert-manager) re-orders the cert on every removal and
        // burns the Let's Encrypt duplicate-certificate limit.
        "sync": pulumi.Bool(true),
    },
},
```

That comment is the summary of the incident. Here is the long version.

## The incident: two owners of one copy

**The earlier change.** After an outage where several nodes went down at once, `cilium-secrets` came back empty and HTTPS broke on recovery. The diagnosis at the time was that Cilium's sync did not re-run after simultaneous node failures. The fix that looked sensible: turn `secretsNamespace.sync` off, and add a *second* cert-manager Certificate, `wildcard-madhan-app-cilium-sds` in `cilium-secrets`, writing directly to the Secret name Envoy's SDS asked for, with the same `dnsNames` (`madhan.app`, `*.madhan.app`). cert-manager recreates a missing Secret on its own, so the copy would heal itself.

**The symptom, later.** Every HTTPS endpoint reset. HTTP through the same Gateway returned 200.

**The wrong guess.** HTTP working while HTTPS fails on the same Gateway is what made this look like a routing fault. It was not one.

**The real cause.** `cilium-secrets` is Cilium's namespace. A foreign Secret parked there kept being removed. Every removal made cert-manager do exactly what it was told: re-issue. Not re-copy, *re-issue*, a brand new ACME order. The duplicate Certificate reached 72 revisions. Let's Encrypt publishes a limit of **5 certificates per exact set of identifiers per 168 hours** (one week), and both Certificates were spending that same budget because they asked for the same identifier set. Eventually:

```text
429 rateLimited: too many certificates (5) already issued for this exact set
of identifiers in the last 168h0m0s
```

With the order refused, `cilium-secrets` had no certificate, the HTTPS listener had nothing to present, and the TLS handshake failed before any HTTP was exchanged. Plain HTTP never needs a certificate, so it kept working.

**The fix.** One Certificate, one owner for the copy. The duplicate Certificate was deleted and `secretsNamespace.sync` turned back on, so Cilium mirrors `kube-system/wildcard-madhan-app-tls` itself. Since the original wildcard in `kube-system` was still valid, HTTPS came back immediately; there was no need to wait out the rate-limit window. In `cert_manager.go` the deleted resource left a note:

```go
// The wildcard is issued exactly once, here. Cilium mirrors it into
// cilium-secrets for Envoy SDS (gatewayAPI.secretsNamespace.sync in
// cilium.go). A second Certificate for the same dnsNames would share an ACME
// identifier set with this one and burn the same 5-per-168h issuance budget.
```

**Prevention.** The general lesson is about ownership. A Certificate is not a copy mechanism; every time its Secret disappears it spends real, rate-limited issuance. If something needs the same bytes in another namespace, copy the Secret, never order it twice. The repo docs now carry a "never add a second Certificate for the same names" warning, and two cheap alarms: a `429` in cert-manager logs, or a Certificate `revision` in the dozens. If you do hit the limit, do not delete and recreate the Certificate; that spends more. Find the duplicate first.

Note that the limit is per *exact* identifier set. The cluster also has a separate Certificate for `argocd.madhan.app` (for the Argo CD server itself); that is a different set and a different budget, so it does not compete with the wildcard.

## Renewal timing

Let's Encrypt certificates are valid for 90 days. cert-manager renews by default when two thirds of the lifetime has passed, i.e. about 30 days before expiry. The live wildcard right now:

```text
notBefore:   2026-10-23T14:34:15Z
renewalTime: 2026-12-22T14:34:14Z
notAfter:    2027-01-21T14:34:14Z
revision:    5
```

That leaves a 30-day window to notice a broken renewal (a revoked Cloudflare token, a missing bootstrap Secret) before anything expires. When renewal happens, cert-manager writes the new pair into `wildcard-madhan-app-tls`, Cilium mirrors it, and Envoy picks it up over SDS without a restart. A healthy steady state is one issuance per ~60 days, far from 5 per week. A revision counter climbing faster than that is a bug, not a renewal.

## Hands-on

All read-only. Adjust names to your cluster.

**1. The desired state and its history.**

```bash
kubectl get certificate -A
kubectl describe certificate wildcard-madhan-app -n kube-system
```

Look for `Ready=True`, the `Not After` and `Renewal Time`, and the `Revision`. A revision far above (age in days / 60) means something keeps triggering issuance.

**2. The ACME objects.**

```bash
kubectl get certificaterequest,order,challenge -A
```

Orders should be `valid`. Challenges exist only during issuance; one stuck `pending` usually means the TXT record never propagated or the API token lacks DNS:Edit. During issuance you can watch the record yourself with `dig +short TXT _acme-challenge.madhan.app @1.1.1.1`.

**3. The Gateway listeners.**

```bash
kubectl get gateway homelab-gateway -n kube-system \
  -o jsonpath='{range .status.listeners[*]}{.name} routes={.attachedRoutes} refs={.conditions[?(@.type=="ResolvedRefs")].status}{"\n"}{end}'
```

Both `http` and `https` should show the same route count and `ResolvedRefs=True`. `False` on `https` means the certificateRef does not resolve.

**4. Is Cilium the owner of the copy?**

```bash
kubectl -n kube-system get cm cilium-config -o yaml | grep -E 'gateway-api-secrets'
```

Expect `enable-gateway-api-secrets-sync: "true"` and `gateway-api-secrets-namespace: cilium-secrets`. Also check that no Certificate lives in that namespace: `kubectl get certificate -n cilium-secrets` should return nothing.

**5. What a browser actually sees.**

```bash
openssl s_client -connect 192.168.1.220:443 -servername grafana.madhan.app </dev/null 2>/dev/null \
  | openssl x509 -noout -subject -issuer -dates -ext subjectAltName
```

The issuer should be a Let's Encrypt intermediate, the SANs `madhan.app` and `*.madhan.app`. If this command gets a reset instead of a certificate while `curl --resolve grafana.madhan.app:80:192.168.1.220 http://grafana.madhan.app/` still answers (`grafana` itself has a public DNS record pointing elsewhere, so pin it to the Gateway IP), you are looking at the incident above.

## Takeaways

- TLS proves a server holds a key; the CA chain proves the key belongs to the name. ACME automates the CA's "do you control this domain?" step.
- A wildcard, or any name that resolves to a private address, needs DNS-01. The cluster then needs DNS write access, not inbound reachability.
- One wildcard Certificate plus one Gateway HTTPS listener means apps add HTTPRoutes and never think about TLS.
- A Certificate is an issuance, not a copy. Two Certificates for the same identifier set share Let's Encrypt's 5-per-168h budget, and a Certificate whose Secret keeps disappearing will spend it all.
- Every copy needs exactly one owner. With Cilium's Gateway, that owner is `secretsNamespace.sync`.

---

**More in this series:** see [the index](README.md).

- [The life of one request: from a browser on the internet to a pod in my living room](packet-journey.md)
- [Cilium and NetBird in the homelab — from first principles](cilium-and-netbird.md)
- [Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles](secrets.md)
- [Distributed block storage under pressure: Longhorn from first principles](longhorn.md)
- [From PCIe to a CUDA kernel: a GPU in Kubernetes from first principles](gpu.md)
- [Desired vs live: GitOps reconciliation from first principles](gitops.md)
- [Go that prints YAML: the workloads code from first principles](cdk8s.md)
- [Seeing inside the cluster: metrics, logs and dashboards from first principles](observability.md)
- **One wildcard certificate: TLS, ACME DNS-01 and Gateway API from first principles** (this guide)
- [An OS with no shell: Talos Linux from first principles](talos.md)
- [One login for everything: OIDC and Authentik from first principles](sso-oidc.md)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
