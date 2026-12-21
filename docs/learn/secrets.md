# Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles

How a public homelab repo keeps every credential out of git, from base64 Secrets up to OpenBao, Kubernetes auth and the Secrets Store CSI driver.

The Falco Sidekick UI chart in my homelab defaults its login to `admin:admin`, and the chart took `webui.user` from its values and rendered it into a Kubernetes Secret. My CI renders every manifest with CDK8s and pushes the output to a public `*-manifests` branch for Argo CD to sync, so that Secret, and the login in it, landed on GitHub. The pipeline did exactly what it was built to do. The fix ([`bcdf868d`](https://github.com/madhank93/homelab/commit/bcdf868d)) moved the login into OpenBao. This post explains how that path works, one layer at a time, and why each layer exists.

## First principles

### Layer 0: a Kubernetes Secret is not secret

A Kubernetes `Secret` looks like this:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: example
data:
  password: aHVudGVyMg==
```

The value is base64. Base64 is an encoding, not encryption. `echo aHVudGVyMg== | base64 -d` returns the plaintext, with no key needed. The Secret API object exists so RBAC can treat it differently from a ConfigMap, so the kubelet can mount it on tmpfs, and so etcd encryption at rest can target it. None of that protects the YAML once it leaves the cluster.

In a GitOps repo the YAML is the source of truth. If a Secret with a `data` field sits in git, the credential sits in git. In my case the repo and its manifests branch are both public, so the rule has to be strict: **no rendered manifest may carry a Secret payload**.

That leaves a chicken-and-egg problem. Pods still need credentials, and the cluster that serves them has to be built and unlocked with credentials of its own.

### Layer 1: encrypt the few secrets you cannot avoid (SOPS and age)

Some secrets are needed before any in-cluster secret store exists. Cert-manager needs a Cloudflare token to issue the wildcard certificate. OpenBao, the secret store itself, needs a key to unseal. These cannot live in OpenBao, because they are what makes OpenBao usable.

For this small set the answer is encryption at rest in git. [SOPS](https://github.com/getsops/sops) encrypts the values in a YAML file and leaves the keys readable. [age](https://github.com/FiloSottile/age) supplies the key pair. The encrypted file is safe to commit. The age private key is not, and it lives only on my laptop.

Decryption has to leave no plaintext on disk. `sops exec-env` decrypts the file into the environment of a single child process and nothing else:

```text
secrets/bootstrap.sops.yaml  (encrypted, in git)
          |
          |  sops exec-env  (age private key on the laptop)
          v
  env vars of ONE process: bash scripts/create-bootstrap-secrets.sh
          |
          |  kubectl apply (stdin heredoc, no file)
          v
  2 Kubernetes Secrets in the cluster, never in git
```

### Layer 2: a real secret store (OpenBao)

SOPS works for a handful of values, but it does not scale to every app. Each app secret would become a Kubernetes Secret in the rendered manifests, and every rotation would need a commit. What is needed is a service that holds secrets, authenticates callers and hands each caller only its own secrets. [OpenBao](https://openbao.org/), the open-source fork of Vault, does this. Secrets live in a KV v2 engine at paths like `secret/grafana`.

OpenBao encrypts its storage with a key that is never written to disk in plaintext. On start it is **sealed**: it can read its storage but cannot decrypt it. **Unsealing** gives it the unseal key (here one key share, threshold one), which lets it decrypt the root key and start serving. Every restart seals it again.

### Layer 3: proving who is asking (Kubernetes auth)

A store that hands out secrets has to know who is calling. Pods already carry an identity: the ServiceAccount token, a JWT signed by the API server. OpenBao's Kubernetes auth method uses it:

```text
pod (SA grafana, ns grafana)
   | 1. login: role=grafana, jwt=<SA token>
   v
OpenBao  --2. TokenReview(jwt)-->  kube-apiserver
   |     <--  "valid: grafana/grafana" --
   | 3. role "grafana" bound to SA grafana in ns grafana?  yes
   | 4. attach policy grafana-policy: read secret/data/grafana
   v
short-lived OpenBao token  -->  read secret/data/grafana only
```

OpenBao does not validate the JWT on its own. It asks the API server through the TokenReview API whether the token is valid and which ServiceAccount it belongs to. The **role** then binds a ServiceAccount name and namespace to a **policy**, and the policy lists the paths that token may read. A compromised Grafana pod can read `secret/data/grafana` and nothing else.

### Layer 4: delivering secrets to pods without app changes (Secrets Store CSI driver)

Most apps do not speak the OpenBao API, and I do not want to add an OpenBao client to each one. The [Secrets Store CSI driver](https://secrets-store-csi-driver.sigs.k8s.io/) moves the login into the kubelet's volume setup:

1. A **SecretProviderClass** declares which provider (OpenBao), which role, and which keys to fetch.
2. A pod declares a **CSI volume** that names that SecretProviderClass.
3. When the kubelet mounts the volume, the CSI driver calls the OpenBao provider, which logs in with *that pod's* ServiceAccount token, fetches the keys and writes them as files into a tmpfs mount.

The app reads a file. It never sees OpenBao.

Some apps cannot read a file. A Helm chart wants an `existingSecret`, or the app only reads environment variables. For those, the SecretProviderClass can carry `secretObjects`, and the driver **mirrors** the fetched values into a regular Kubernetes Secret. That Secret exists only in the cluster, never in git.

The key detail is that the mirror is a side effect of the mount. The driver runs inside the mount call for a pod. No pod mounting the volume means no mount call, no fetch, and no Secret. A SecretProviderClass on its own does nothing.

## How this homelab wires it

### The bootstrap set

[`scripts/create-bootstrap-secrets.sh`](../../scripts/create-bootstrap-secrets.sh) creates exactly two in-cluster Secrets: `openbao/openbao-unseal-key` and `cert-manager/cloudflare-api-token`. It refuses to run unless its variables arrive from the environment, and `just create-secrets` is the only caller:

```make
create-secrets:
    SOPS_AGE_KEY_FILE="$HOME/.config/sops/age/keys.txt" \
      sops exec-env secrets/bootstrap.sops.yaml 'bash scripts/create-bootstrap-secrets.sh'
```

Each Secret carries one annotation:

```yaml
metadata:
  name: openbao-unseal-key
  namespace: openbao
  annotations:
    argocd.argoproj.io/sync-options: Prune=false
```

Argo CD owns the `openbao` namespace, but not this Secret, which is applied by hand from the laptop. `Prune=false` tells Argo CD never to delete it, even though it does not appear in the desired state. Without the annotation, a sync with pruning enabled could remove the unseal key, and OpenBao would stay sealed after its next restart.

### OpenBao and the unseal sidecar

[`workloads/secrets/openbao.go`](../../workloads/secrets/openbao.go) deploys OpenBao standalone with file storage on Longhorn, the injector disabled and the CSI provider enabled. Unsealing is done by a second container in the server pod:

```go
// A sidecar, not an init container: the server must be running to
// accept unseal requests. First boot still needs `just openbao-init`.
"extraContainers": []map[string]any{{
    "name": "unseal",
    "command": []string{"sh", "-c", `while true; do
  STATUS=$(bao status -format=json 2>/dev/null || echo '{"sealed":true}')
  if echo "$STATUS" | grep -q '"sealed":true'; then
    bao operator unseal "$OPENBAO_UNSEAL_KEY" 2>/dev/null || true
  fi
  sleep 15
done`},
    // OPENBAO_UNSEAL_KEY from secretKeyRef openbao-unseal-key, BAO_ADDR=http://127.0.0.1:8200
}},
```

Why not an init container? The order of a pod's startup answers it:

```text
init containers  ->  run one at a time, each must EXIT 0
                     |  the openbao server container has not started yet
                     v
app containers   ->  openbao server + unseal sidecar start together
```

`bao operator unseal` is an HTTP call to a running server. An init container runs before the server process exists, so there is nothing listening on `127.0.0.1:8200`. The init container either fails, blocking the pod forever, or gives up and lets the server start sealed. A sidecar in `extraContainers` runs next to the server, shares its network namespace, so `127.0.0.1` reaches it, and keeps looping. A later re-seal is undone within 15 seconds. Only this container gets the unseal key in its environment.

The very first initialisation is manual. `just openbao-init` runs `bao operator init` with one key share, writes the unseal key to a mode-600 file for me to move into SOPS, unseals once and revokes the initial root token at once.

### Kubernetes auth, roles and policies

[`scripts/openbao-setup.sh`](../../scripts/openbao-setup.sh) configures the auth method and one role per app. It loops over a list of `app:ServiceAccount` pairs:

```bash
roles="grafana:grafana harbor:secret-sync n8n:n8n netbird:default falco:secret-sync ..."

for role in $roles; do
  app="${role%%:*}"; sa="${role#*:}"
  printf 'path "secret/data/%s" {\n  capabilities = ["read"]\n}\n' "$app" |
    bao_stdin policy write "$app-policy" -
  bao write "auth/kubernetes/role/$app" \
    bound_service_account_names="$sa" \
    bound_service_account_namespaces="$app" \
    policies="$app-policy" ttl=1h
done
```

Each app gets a read-only policy on its own path, a role bound to one ServiceAccount in its own namespace, and a one-hour token TTL. The script also seeds missing KV keys, with random values or, for OAuth client secrets, values from SOPS, and never overwrites keys that already exist. That matters for n8n, whose encryption key must never change.

The script handles its own credential carefully. It generates a root token from the unseal key, passes it to `bao` as the first line of stdin so it never shows up in a process list, and revokes it in an `EXIT` trap.

### The kit helpers

Every app goes through the same two helpers in [`workloads/kit/kit.go`](../../workloads/kit/kit.go). `kit.SecretProviderClass` names the OpenBao role after the app and points each object at `secret/data/<role>`:

```go
spec := map[string]any{
    "provider": "openbao",
    "parameters": map[string]any{
        "vaultAddress": config.C.OpenBaoAddr, // http://openbao.openbao.svc.cluster.local:8200
        "roleName":     role,
        "objects":      strings.Join(objs, "\n"),
    },
}
if len(sync) > 0 {
    spec["secretObjects"] = []map[string]any{
        {"secretName": secretName, "type": "Opaque", "data": data},
    }
}
```

`kit.SecretsVolume` and `kit.SecretsMount` add the CSI volume at `/mnt/secrets`. `SecretsVolumeValues` and `SecretsMountValues` produce the same thing in Helm-values form for charts that accept `extraVolumes`.

The [CSI driver chart](../../workloads/secrets/csi_driver.go) runs with `syncSecret.enabled: true`, so `secretObjects` work, and with rotation polling every two minutes. Its DaemonSet tolerates every taint, so the tainted GPU worker can serve mounts too.

### Pattern A: file only

When the app can read a file, no Kubernetes Secret object needs to exist. Grafana's admin password works this way ([`grafana.go`](../../workloads/monitoring/grafana.go)):

```go
"env": map[string]any{
    "GF_SECURITY_ADMIN_USER":     "admin",
    "GF_SECURITY_ADMIN_PASSWORD": "$__file{/mnt/secrets/ADMIN_PASSWORD}",
},
"extraVolumes":      []map[string]any{kit.SecretsVolumeValues("grafana-secrets")},
"extraVolumeMounts": []map[string]any{kit.SecretsMountValues()},
```

The env var holds a *reference*, not a value. `$__file{...}` is expanded by Grafana itself when it reads its configuration. This is the preferred pattern because the value never appears in `kubectl get secret`.

### Pattern B: synced Secret

When a chart wants `existingSecret`, or the app reads only environment variables, the SecretProviderClass gets `secretObjects`. Grafana's OIDC client secret uses this pattern. It is mirrored into `grafana-oauth-secret` under the key `GF_AUTH_GENERIC_OAUTH_CLIENT_SECRET` and loaded with `envFromSecret`. n8n, NetBird, CS2, Homepage and Headlamp work the same way. Each of their pods mounts the CSI volume, so the mirror happens.

Harbor and the Falco Sidekick UI are harder: their charts offer no way to add a volume to their pods. For them `kit.SecretSync` deploys a pod whose only job is to hold the mount:

```go
// SecretSync runs a pause pod that only mounts SecretsVolume, for charts that
// cannot mount extra volumes themselves; the mount triggers the Secret mirror.
Containers: &[]*k8s.Container{{
    Name:         jsii.String("pause"),
    Image:        jsii.String(config.ContainerImage("pause").Ref()),
    VolumeMounts: &[]*k8s.VolumeMount{SecretsMount()},
}},
```

This is why the role list in `openbao-setup.sh` binds `harbor` and `falco` to the ServiceAccount `secret-sync` rather than to the app's own. The pause pod is the one that logs in.

### The guards

Conventions drift, so three checks back them up:

- **CI guard.** [`scripts/manifest-secret-guard.sh`](../../scripts/manifest-secret-guard.sh) runs on the synthesized `app/` directory before publishing. Any `kind: Secret` with non-empty `data` or `stringData` fails the build, unless its file is in [`manifest-secret-allowlist.txt`](../../scripts/manifest-secret-allowlist.txt). The allowlist holds existing chart-rendered Secrets (Harbor internals, a Falcosidekick Secret, a few upstream Kubeflow defaults, VictoriaMetrics) that are being moved to OpenBao. It **may only shrink**: an entry that no longer renders a Secret is also a failure, so a fixed leak cannot be quietly re-added later. `TestNoSecretPayloads` in [`workloads/policy_test.go`](../../workloads/policy_test.go) enforces the same rule in `go test`.
- **Agent hook.** [`.claude/hooks/block-secrets.sh`](../../.claude/hooks/block-secrets.sh) blocks any shell command that touches a SOPS file, runs `sops` decrypt or exec-env, reads Secret data with `kubectl get secret -o ...`, or runs `bao kv get` or `bao read`. The AI assistant I use can work on this repo without the plaintext ever entering its transcript. Names and `kubectl describe` (byte counts only) stay allowed.
- **Root token never at rest.** One-off recipes that need root generate a token from the unseal key for that one command and revoke it on exit. `just openbao-token`, for a UI login, refuses to print to a terminal and is revoked with `just openbao-revoke`.

## The incidents, explained by the mechanism

### Falco: the chart default that went public

- **Symptom:** the falcosidekick chart defaults `webui.user` to `admin:admin` and renders it into a Secret, which landed on the public manifests branch.
- **Real cause:** Layer 0. The chart turns a value into a base64 Secret at synth time, and synth output is public. Setting a stronger value in chart values would not help: it would be rendered and published the same way.
- **Fix:** the login moved to `secret/falco` in OpenBao, with a SecretProviderClass that mirrors it into `falcosidekick-ui-auth`. Because the UI chart cannot add volumes, `kit.SecretSync` provides the mount that triggers the mirror.
- **Prevention:** the manifest guard and `TestNoSecretPayloads` now fail on any new Secret payload.

### Grafana: the file variable that stopped working

- **Symptom:** Grafana read its admin password from `GF_SECURITY_ADMIN_PASSWORD__FILE=/mnt/secrets/ADMIN_PASSWORD`. A chart upgrade switched to an image where that variable is no longer supported.
- **Real cause:** the `GF_*__FILE` variables are handled by the `/run.sh` entrypoint script of the classic image. The new chart moved to a distroless image with a read-only root filesystem and no `/run.sh`, so nothing would read the variable. The CSI file itself was unaffected.
- **Fix:** Grafana's own `$__file{}` config provider, which the binary expands itself ([`615f27dd`](https://github.com/madhank93/homelab/commit/615f27dd)). The same CSI file, a different reader.
- **Prevention:** Pattern A depends on the *app* reading the file. When the image changes, check who does the reading.

### "The synced Secret was never created"

This is the most common failure with Pattern B. The SecretProviderClass is applied and listed, but the Secret the app expects does not exist. The repo's docs put it plainly: this almost always means no pod mounts the volume. That is Layer 4: no running pod mounts the CSI volume, so the driver never runs. Check the mount first. For a chart that cannot mount, add `kit.SecretSync`.

## Hands-on

None of these print a secret value.

**1. List the SecretProviderClasses.** One per app, in the app's namespace:

```bash
kubectl get secretproviderclass -A
```

**2. Confirm a pod actually mounts the CSI volume.** This is the mount that fetches and mirrors:

```bash
kubectl describe pod -n harbor -l app=secret-sync | grep -A6 'openbao-secrets:'
```

Look for `Type: CSI`, `Driver: secrets-store.csi.k8s.io` and `VolumeAttributes: secretProviderClass=harbor-secrets`. If a mount fails, look in the pod's events for a mount failure and the provider's error message; a role bound to a different ServiceAccount is one cause to check.

**3. See which pods hold mounts.** The driver records one status object per mounted pod:

```bash
kubectl get secretproviderclasspodstatuses -A
```

No entry for an SPC means nothing mounts it, so no Secret will be mirrored.

**4. Check that the mirrored Secret exists, by name and size only.**

```bash
kubectl describe secret -n grafana grafana-oauth-secret
```

`describe` shows key names and byte counts, never values.

**5. Check the seal state.**

```bash
kubectl exec -n openbao openbao-0 -c openbao -- bao status
```

`Sealed false` is the healthy state, and with a single-key init `Total Shares` and `Threshold` both read 1. `bao status` needs no token and shows no secret data. If it reads `Sealed true` for more than about 15 seconds, check the `unseal` container's logs and that `openbao-unseal-key` exists.

**6. Run the publish guard locally.**

```bash
just synth && ./scripts/manifest-secret-guard.sh app
```

Each `allowlisted:` line is a known leak still waiting to move to OpenBao.

## Takeaways

- A Kubernetes Secret in git is plaintext. In a GitOps repo, "no secrets in git" means no rendered Secret payloads, and that needs an automated check, not a convention.
- Split secrets by when they are needed. A small bootstrap set, encrypted with SOPS and age and applied through `sops exec-env`, unlocks a runtime store that holds everything else.
- Unsealing is a call to a running server, so it belongs in a sidecar next to the server and never in an init container that runs before it.
- With the Secrets Store CSI driver, the pod's volume mount is the trigger. No mount means no fetch and no synced Secret. A pause pod is a valid way to hold the mount open.
- Prefer file-only delivery, but confirm that the app itself reads the file and not an entrypoint script the next image may drop.

---

**More in this series:** see [the index](README.md).

- [The life of one request: from a browser on the internet to a pod in my living room](packet-journey.md)
- [Cilium and NetBird in the homelab — from first principles](cilium-and-netbird.md)
- **Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles** (this guide)
- [Distributed block storage under pressure: Longhorn from first principles](longhorn.md)
- [From PCIe to a CUDA kernel: a GPU in Kubernetes from first principles](gpu.md)
- [Desired vs live: GitOps reconciliation from first principles](gitops.md)
- [Go that prints YAML: the workloads code from first principles](cdk8s.md)
- [Seeing inside the cluster: metrics, logs and dashboards from first principles](observability.md)
- [One wildcard certificate: TLS, ACME DNS-01 and Gateway API from first principles](tls.md)
- [An OS with no shell: Talos Linux from first principles](talos.md)
- [One login for everything: OIDC and Authentik from first principles](sso-oidc.md)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
