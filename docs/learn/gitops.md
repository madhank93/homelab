# Desired vs live: GitOps reconciliation from first principles

How a Go program in git becomes running pods through CDK8s, a manifests branch and Argo CD, and why the diff between desired and live state is harder than it looks.

Every StatefulSet in my homelab showed **OutOfSync** in Argo CD, permanently, while the pods themselves were fine. The diff pointed at three fields inside `volumeClaimTemplates` that I had never written. I added an `ignoreDifferences` rule to the Application, and it changed nothing. The fix that worked lives somewhere else entirely, and understanding why takes the whole stack, from the control loop up.

## First principles

### 1. A controller is a loop that compares two things

Kubernetes does not execute commands. It stores objects, and controllers watch those objects and nudge the world toward them. Every controller runs the same loop:

```text
        +--------------------+
        |  desired (spec)    |  <- what someone asked for
        +---------+----------+
                  |
                  v
   observe --> compare --> act --> observe ...
                  ^
                  |
        +---------+----------+
        |  live (status,     |  <- what actually exists
        |  child objects)    |
        +--------------------+
```

The Deployment controller compares `spec.replicas` with the ReplicaSets it owns. The kubelet compares the pod spec with the containers running on its node. Nobody "runs" a change; you rewrite the desired state and the loops converge on it. If a pod dies, nothing special happens: the next loop iteration notices the gap and closes it.

### 2. Declarative state needs a home, and the API server is a bad one

The desired state lives in etcd, behind the API server. That is the controllers' source of truth, but it is a terrible source of truth for humans. Anyone with `kubectl edit` can change it, there is no review, no history, and no way to rebuild the cluster from it if it is lost.

So the idea behind GitOps is to add one more control loop on top, with the same shape:

```text
   git (desired)  --compare-->  API server (live)  --compare-->  nodes (live)
        ^                             ^
   Argo CD loop                 Kubernetes controllers
```

Argo CD treats git as the spec and the API server objects as the status. Its "act" step is an apply. Once you have that, `kubectl edit` stops being a change mechanism: with `selfHeal` on, Argo CD reverts it on the next pass.

### 3. Git should hold YAML, but humans should not write it

Argo CD wants plain manifests. Writing hundreds of them by hand means copy-pasted labels, Helm values buried in strings, and no compiler. My answer is [CDK8s](https://cdk8s.io/) in Go: a program whose output is YAML. The program is the source; the YAML is a build artifact.

That raises the next question: where does the artifact live? If Argo CD synthesized the Go itself, it would need a Go toolchain and plugins inside the cluster. Instead, CI builds it and commits the output to a separate branch. Argo CD only ever reads YAML.

### 4. Comparing YAML with live objects is not a text diff

This is where most of the pain comes from. The object you send is not the object that comes back. Between your apply and the stored object, the API server:

- fills defaults (`imagePullPolicy`, `volumeMode: Filesystem`, `revisionHistoryLimit`),
- runs mutating admission webhooks,
- and lets other controllers write fields on the same object (`status`, replica counts, CA bundles).

So "is it in sync?" really means "do the fields *I* own match what *I* asked for?". That needs a notion of ownership, which is what server-side apply provides.

### 5. Client-side apply vs server-side apply

Classic `kubectl apply` is **client-side**. It works out what changed with a three-way merge between your new file, the live object, and the previous file. Where does it keep the previous file? In an annotation on the object itself, `kubectl.kubernetes.io/last-applied-configuration`, a JSON copy of the whole manifest.

**Server-side apply** (SSA) moves that bookkeeping into the API server. Every field records which *field manager* last set it, in `metadata.managedFields`:

```text
metadata:
  managedFields:
  - manager: argocd-controller        operation: Apply    # fields from git
  - manager: kube-controller-manager  operation: Update   # status, etc.
  - manager: kubectl-rollout          operation: Update   # restartedAt annotation
```

When a second manager tries to apply a field that another manager owns, the API server returns a **conflict** instead of silently overwriting it. You can force the write and take ownership, but you have to say so explicitly.

Two things follow from this. There is no giant annotation any more. And a diff tool can ask the API server for a dry-run apply and compare the *result* with the live object, so defaults and webhooks are already applied on both sides. That is what Argo CD's server-side diff does. It is opt-in, and this cluster does not enable it: with the `ServerSideApply=true` sync option and no `controller.diff.server.side` setting, Argo CD uses its structured-merge diff, which compares by field ownership instead.

## How this homelab wires it

The pipeline has four hops, and one value in a config file selects which branch the cluster follows.

```text
 workloads/*.go  --push v0.1.8-->  GitHub Actions  --push-------->  v0.1.8-manifests
  (CDK8s, Go)                      go run .                          app dirs
                                   secret guard                         |
                                                                        v
 config/config.yml                                         ApplicationSet (git dir generator)
 manifests_branch ---- just core platform up (Pulumi) ---->   one Application per dir
                                                                        |
                                                                        v
                                                              server-side apply
```

### The apps table

[`workloads/main.go`](../../workloads/main.go) is a table. Each row is one directory of output, which becomes one Argo CD Application:

```go
var apps = []struct {
	dir   string
	build func(app cdk8s.App)
}{
	{"longhorn", func(a cdk8s.App) { storage.NewLonghornChart(a, "longhorn-app", "longhorn-system") }},
	{"openbao", func(a cdk8s.App) { secrets.NewOpenBaoChart(a, "openbao-app", "openbao") }},
	{"n8n", func(a cdk8s.App) { automation.NewN8nChart(a, "n8n-app", "n8n") }},
	// ...
}

func main() {
	for _, entry := range apps {
		app := cdk8s.NewApp(&cdk8s.AppProps{
			Outdir:         jsii.String("../app/" + entry.dir),
			YamlOutputType: cdk8s.YamlOutputType_FILE_PER_RESOURCE,
		})
		entry.build(app)
		app.Synth()
	}
}
```

Adding an app means adding a row. `app/` is gitignored on the source branches; it only exists as build output.

### CI publishes the manifests branch

[`.github/workflows/cdk8s-seal-publish.yml`](../../.github/workflows/cdk8s-seal-publish.yml) runs on pushes to `main` and `v*` branches that touch `workloads/`, `config/` or a few CI files. It lints, tests, runs `go run .`, builds the Kubeflow kustomization, refuses to publish any rendered Secret payload, and then commits `app/` to a branch named after the source branch:

```yaml
      - name: Deploy Manifests to Branch
        uses: peaceiris/actions-gh-pages@84c30a85... # v4.1.0
        with:
          publish_dir: ./app
          publish_branch: ${{ github.ref_name }}-manifests
          keep_files: false
```

`keep_files: false` matters: an app removed from the table disappears from the branch, and with `prune` on, from the cluster. The workflow also triggers on branch `create`, so cutting a new release branch publishes its manifests branch before anything points at it.

### One value selects what the cluster runs

[`config/config.yml`](../../config/config.yml):

```yaml
# Branch Argo CD syncs from; CI publishes synth output to it.
manifests_branch: v0.1.8-manifests
# true pauses Argo CD auto-sync; sync apps one at a time with `just argocd-sync <app>`.
argocd_manual_sync: false
```

`main-manifests` is published too, but nothing syncs it. Promoting a release is a one-line change here, followed by `just core platform up`.

### The ApplicationSet

Argo CD itself is installed by Pulumi, not by Argo CD. [`core/platform/argocd.go`](../../core/platform/argocd.go) creates one ApplicationSet with a git directory generator. Every top-level directory on the manifests branch becomes an Application with the same name, deployed to the namespace with the same name:

```go
"generators": []map[string]any{{
	"git": map[string]any{
		"repoURL":     "https://github.com/madhank93/homelab.git",
		"revision":    config.C.ManifestsBranch,
		"directories": []map[string]any{{"path": "*"}},
	},
}},
```

and every generated Application gets the same sync policy:

```go
syncPolicy := map[string]any{
	// Server-side apply avoids the last-applied-configuration annotation,
	// which large CRDs overflow (256 KiB annotation limit).
	"syncOptions": []string{"CreateNamespace=true", "ServerSideApply=true"},
}
if !config.C.ArgoCDManualSync {
	syncPolicy["automated"] = map[string]any{"prune": true, "selfHeal": true}
}
```

## The incidents, explained by the mechanism

### ServerSideApply=true: the CRD that would not fit

**Symptom.** When I added kube-prometheus-stack, its CRDs could not be applied.

**Cause.** Client-side apply. Argo CD was applying with the classic three-way merge, which writes the entire manifest into `last-applied-configuration`. The Kubernetes API caps the total size of an object's annotations at 256 KiB, and the Prometheus Operator CRDs are bigger than that on their own. The apply could never succeed, whatever the content.

**Fix.** `ServerSideApply=true` in the ApplicationSet's `syncOptions`. With SSA there is no annotation; field ownership lives in `managedFields`. The stack has since been replaced by VictoriaMetrics, but the option stayed on for every app, and it still earns its place. On my cluster today the largest CRD specs are Kyverno's `policies` and `clusterpolicies` at roughly 650 KB of JSON each, and the Prometheus Operator's `prometheuses` CRD at about 475 KB. None of them could be applied client-side.

**Prevention.** It is set once, in the template, so a new app cannot forget it.

### StatefulSets that were never in sync

**Symptom.** The hook at the top: every StatefulSet stuck OutOfSync, the diff showing `apiVersion`, `kind` and `spec.volumeMode` on each entry of `volumeClaimTemplates`.

**Cause of the diff.** CDK8s renders a volume claim template as a bare PVC spec, and the generated `KubePersistentVolumeClaimProps` type has no `apiVersion` or `kind` fields at all. The API server, on admission, fills them in, and defaults `volumeMode: Filesystem`. Desired and live really are different, and the difference is harmless.

**Wrong guess.** Ignore those fields on the Application. That was my first fix, in the ApplicationSet template:

```go
{
	"kind":              "StatefulSet",
	"jqPathExpressions": []string{".spec.volumeClaimTemplates[].apiVersion", ".spec.volumeClaimTemplates[].kind"},
},
```

It did nothing.

**Real cause.** The rule was incomplete. It listed `apiVersion` and `kind`, but not `spec.volumeMode`, so every StatefulSet still differed on that field and stayed OutOfSync.

**Fix.** Move the rule to `argocd-cm` as a global resource customization covering all three fields, so it applies to every StatefulSet in every app. The comment in the code blames server-side diff; that premise does not hold, since this cluster never enabled it.

```go
// Kubernetes adds apiVersion, kind and volumeMode to StatefulSet
// volumeClaimTemplates, which CDK8s omits. Set globally because
// per-Application jqPathExpressions are not applied to live state
// under server-side diff.
"resource.customizations.ignoreDifferences.apps_StatefulSet": pulumi.String(
	"jqPathExpressions:\n" +
		"  - .spec.volumeClaimTemplates[]?.apiVersion\n" +
		"  - .spec.volumeClaimTemplates[]?.kind\n" +
		"  - .spec.volumeClaimTemplates[]?.spec.volumeMode\n",
),
```

The same file now carries two more of these for the same reason: aggregated ClusterRoles, whose `rules` Kubernetes fills in, and CRDs, which gain `.spec.conversion` and `.status` after apply.

**Prevention.** If a whole *kind* drifts the same way in every app, the rule belongs in `argocd-cm`, not on an Application. Per-Application `ignoreDifferences` is still the right place for genuinely app-specific drift, like the VictoriaMetrics operator regenerating its webhook CA bundle on every restart.

### The selector that cannot change

**Symptom.** When I moved n8n from the community chart to the 8gears chart, Argo CD could not update the existing Deployment because its `spec.selector` had changed.

**Cause.** A Deployment's `spec.selector` is immutable after creation. It is how the Deployment finds its ReplicaSets and pods; changing it in place would orphan them. The new chart labelled its pods differently, so the desired selector differed from the live one, and no apply, client-side or server-side, is allowed to change it. Reconciliation cannot converge, because the only path from live to desired goes through a delete.

**Fix.** Delete the Deployment once (`kubectl delete deployment` in the n8n namespace) and let Argo CD recreate it from git. This is the one kind of manual step that fits the GitOps rule: it changes nothing that git does not already describe, it just clears the way for the controller.

**Prevention.** Treat a chart migration as a replace, not an update, and expect it for any chart change that touches selector labels.

### The Pulumi side: a field owned by `kubectl-patch`

SSA ownership is not only Argo CD's concern. Pulumi's Kubernetes provider also applies server-side, under its own field manager. Once, a `pulumi up` failed with a conflict naming the manager `kubectl-patch`: a field on a Pulumi-managed object had been changed by hand with `kubectl patch` at some point, and the API server now recorded `kubectl-patch` as its owner.

This is SSA doing its job: two writers disagree about a field, and the API server refuses to pick a winner silently. The fix is to tell Pulumi to take ownership:

```go
Metadata: &metav1.ObjectMetaArgs{
	Annotations: pulumi.StringMap{
		"pulumi.com/patchForce": pulumi.String("true"),
	},
},
```

Run `up` once, so Pulumi force-applies and becomes the owner, then remove the annotation and run `up` again. Leaving it on permanently would hide the next real conflict.

## Hands-on

All of these are read-only.

**1. See who owns which fields.**

```bash
kubectl get statefulset -A --show-managed-fields -o json \
  | jq -r '.items[] | .metadata.namespace + "/" + .metadata.name + ": " +
      ([.metadata.managedFields[] | .manager + "(" + .operation + ")"] | join(", "))'
```

On my cluster each StatefulSet that Argo CD deploys lists `argocd-controller(Apply)` next to `kube-controller-manager(Update)`, and OpenBao also has `kubectl-rollout(Update)` from a restart. The Argo CD controller itself shows `pulumi-resource-kubernetes(Update)`, and the VictoriaMetrics Alertmanager, created by its operator, shows `app(Update)`. `Apply` means SSA; `Update` means a classic write.

**2. Check whether objects still carry the client-side annotation.**

```bash
kubectl get deploy -A -o json | jq -r '.items[]
  | select(.metadata.annotations["kubectl.kubernetes.io/last-applied-configuration"])
  | .metadata.namespace + "/" + .metadata.name'
```

Anything listed was applied client-side at some point.

**3. Find the CRDs too big for client-side apply.**

```bash
kubectl get crd -o json \
  | jq -r '.items[] | "\(.spec | tojson | length) \(.metadata.name)"' | sort -rn | head
```

Anything over about 262,000 bytes cannot fit in a 256 KiB annotation.

**4. Watch the API server fill defaults.** Dry-run a minimal object and compare it with what you sent:

```bash
kubectl create deployment demo --image=nginx --dry-run=server -o yaml | less
```

Look for `imagePullPolicy`, `revisionHistoryLimit`, `strategy` and `terminationMessagePath`: none of them came from you.

**5. See which drift rules are global.**

```bash
kubectl get cm argocd-cm -n argocd -o json \
  | jq -r '.data | keys[] | select(startswith("resource.customizations.ignoreDifferences"))'
```

**6. Read the sync status the loop computed.**

```bash
kubectl get applications -n argocd
```

## Takeaways

- GitOps is one more control loop: git is the spec, the API server is the status, and Argo CD's act step is an apply. Everything else follows from that.
- Keep generation out of the cluster. CI turns Go into YAML on a manifests branch; Argo CD only reads YAML, and one config value picks the branch.
- Server-side apply replaces a size-limited annotation with per-field ownership in `managedFields`. Turn it on for every app, not just the ones with big CRDs.
- When a whole kind drifts identically in every app, put the ignore rule in `argocd-cm`, once, and make sure it lists every drifting field.
- Some differences cannot be reconciled: immutable selectors need a delete, and SSA conflicts need an explicit decision about who owns the field.

---

**More in this series:** see [the index](README.md).

- [The life of one request: from a browser on the internet to a pod in my living room](packet-journey.md)
- [Cilium and NetBird in the homelab — from first principles](cilium-and-netbird.md)
- [Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles](secrets.md)
- [Distributed block storage under pressure: Longhorn from first principles](longhorn.md)
- [From PCIe to a CUDA kernel: a GPU in Kubernetes from first principles](gpu.md)
- **Desired vs live: GitOps reconciliation from first principles** (this guide)
- [Go that prints YAML: the workloads code from first principles](cdk8s.md)
- [Seeing inside the cluster: metrics, logs and dashboards from first principles](observability.md)
- [One wildcard certificate: TLS, ACME DNS-01 and Gateway API from first principles](tls.md)
- [An OS with no shell: Talos Linux from first principles](talos.md)
- [One login for everything: OIDC and Authentik from first principles](sso-oidc.md)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
