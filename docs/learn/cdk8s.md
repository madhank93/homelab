# Go that prints YAML: the workloads code from first principles

How `workloads/` turns one Go program into two dozen directories of Kubernetes manifests: constructs, the apps table, the `kit` helpers, three ways to produce an object, and the tests that inspect the output before anything is published.

In February 2026 a review of the CDK8s code found four problems, and none of them was in a compiler's reach. The n8n chart ran an image tagged `latest`. Headlamp's Helm chart had no version at all, so every synth could pull a different one. Another chart bundled an nginx subchart that rendered a cluster-wide `ValidatingWebhookConfiguration` even with ingress disabled. And five app directories (`grafana`, `harbor`, `n8n`, `headlamp`, `rancher`) were simply missing from `app/`, because synthesis read credentials from environment variables and panicked in CI where they were not set.

Each of those is a property of the *output*, not of the Go source, and the code that exists today is shaped around that lesson: synthesis takes no secrets, every version comes from one file, and tests read the rendered YAML.

## First principles

### 1. A construct tree, walked once

CDK8s is a library for building a tree of objects in a real programming language and then printing it. Three node types matter:

```text
App                    one output directory, one synth() call
 └── Chart             a group of objects sharing a namespace
      ├── ApiObject    one Kubernetes object (typed or raw)
      └── Helm         a chart rendered with `helm template`, many ApiObjects
```

Every node has an id that is unique among its siblings, and the path of ids from the root identifies it. When an object is given no `metadata.name`, CDK8s derives one from that path plus a short hash, which is stable but unreadable. The kit helpers here always set explicit names.

`app.Synth()` walks the tree once and writes YAML. Nothing is sent to a cluster. That is the whole contract: a CDK8s program is a function from source code to files.

### 2. Three ways to get an object

| Source of truth for the shape | CDK8s construct | What you get |
|---|---|---|
| The Kubernetes OpenAPI schema | Generated classes (`k8s.NewKubeDeployment`, ...) | Typed Go structs; a misspelled field does not compile |
| A Helm chart | `cdk8s.NewHelm`, or a class generated from a chart | Whatever the chart templates; values are a map |
| Nothing (a CRD with no generated class) | `cdk8s.NewApiObject` + a JSON patch | An untyped `spec`; only the API server checks it |

The generated classes come from `cdk8s import`, which reads a schema or a chart and writes Go bindings. They are code, so they are checked in and regenerated rather than edited.

`NewHelm` shells out to the `helm` binary at synth time and turns every rendered document into an ApiObject in the tree. That means synthesis needs `helm` and network access to the chart repository, and it means a chart can add objects you never wrote, like that nginx webhook.

### 3. Synthesis should be a pure function

If synthesis reads the environment, it renders different YAML on a laptop and in CI, or fails in one and not the other. If it embeds a secret, the secret ends up in a public branch. If it iterates a Go map, two runs can order things differently and a diff of `app/` stops meaning anything.

So the rules are: no credentials at synth time (secrets are fetched by pods at runtime, see [the secrets guide](secrets.md)), every version pinned in a file, and deterministic output so that "did my refactor change anything?" is answered by `diff -r`.

### 4. Check the output, not the source

A Helm chart can render a Secret or an unpinned image that appears nowhere in the Go code. Grepping the source for `latest` would have caught the n8n tag and missed anything a chart defaults. The reliable check is to synthesize everything and walk the resulting objects, which is what the policy tests here do.

## How this homelab wires it

### The layout

```text
workloads/
├── main.go           the apps table: one entry per Argo CD Application
├── policy_test.go    tests over the synthesized output of every app
├── cdk8s.yaml        what `cdk8s import` generates into imports/
├── imports/          generated bindings (k8s + a few Helm charts); never hand-edited
├── kit/              shared helpers: namespace, route, OpenBao secrets
└── ai/ automation/ databases/ gaming/ hardware/ management/ monitoring/
    networking/ observability/ registry/ secrets/ security/ storage/ support/
                      one package per domain, one New<Name>Chart per app
```

Settings and pins live outside the module, in [`config/`](../../config/), so `core/`, `workloads/` and the justfile read the same values.

### The apps table

[`workloads/main.go`](../../workloads/main.go) is a slice of `{dir, build}` pairs and a loop:

```go
var apps = []struct {
	dir   string
	build func(app cdk8s.App)
}{
	{"longhorn", func(a cdk8s.App) { storage.NewLonghornChart(a, "longhorn-app", "longhorn-system") }},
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

Each entry gets its own `App`, so each lands in its own directory under `app/`. `FILE_PER_RESOURCE` writes one file per object, named `<Kind>.<name>.k8s.yaml`, which is why the Secret allowlist can name individual files such as `harbor/Secret.harbor-core.k8s.yaml`.

An entry can build more than one chart into the same directory: `kubeflow` adds both the Kubeflow chart and the notebook gateway controller. One directory is one Argo CD Application, named after the directory. How that directory becomes an Application, and how the manifests branch is published, is the subject of [the GitOps guide](gitops.md).

The directory name is also the Application's default destination namespace, which only applies to objects that do not carry one. Most entries keep `dir` and namespace equal. A few do not: `longhorn` deploys to `longhorn-system`, `csi-driver` and `metrics-server` to `kube-system`, `cnpg-operator` to `cnpg-system`, and `argocd-monitor` to `argocd`. That works because every namespaced object in those directories carries an explicit namespace.

### One chart function

Every app follows the same shape. [`workloads/support/reloader.go`](../../workloads/support/reloader.go) is the smallest:

```go
func NewReloaderChart(scope constructs.Construct, id string, namespace string) cdk8s.Chart {
	chart := cdk8s.NewChart(scope, jsii.String(id), &cdk8s.ChartProps{
		Namespace: jsii.String(namespace),
	})

	reloader := config.HelmChart("reloader")
	cdk8s.NewHelm(chart, jsii.String("reloader"), &cdk8s.HelmProps{
		Chart:       jsii.String("reloader"),
		Repo:        jsii.String(reloader.Repo),
		Version:     jsii.String(reloader.Version),
		ReleaseName: jsii.String("reloader"),
		Namespace:   jsii.String(namespace),
	})

	return chart
}
```

`ChartProps.Namespace` stamps the namespace onto every object in the chart. Most charts also call `kit.Namespace` first so the Namespace object itself is part of the Application.

### Pins: one file, lookups that panic

Versions never appear at the call site. [`config/versions.yaml`](../../config/versions.yaml) has a `charts:` map (repo and version) and an `images:` map (image and tag), and [`config/config.go`](../../config/config.go) reads them:

```go
func HelmChart(name string) Chart {
	c, ok := V.Charts[name]
	if !ok {
		panic("versions.yaml: no chart " + name)
	}
	return c
}
```

`ContainerImage` does the same for images, and `Image.Ref()` returns `image:tag`. A typo panics at synth instead of rendering an empty version, which is exactly the Headlamp failure turned into a crash. [`config/config_test.go`](../../config/config_test.go) goes one step further: `TestReferencedPinsExist` scans the Go source of `workloads/` and `core/` for every `config.HelmChart("...")` and `config.ContainerImage("...")` call and fails if a name has no entry, so the panic is found by `go test`, not by a deploy.

Non-version settings come from `config.C`, decoded from [`config/config.yml`](../../config/config.yml): the domain (`config.C.Host("n8n")` is `n8n.<domain>`), the shared Gateway, the OpenBao address, the manifests branch.

### The kit helpers

[`workloads/kit/kit.go`](../../workloads/kit/kit.go) holds what nearly every chart repeats.

| Helper | Renders | Notes |
|---|---|---|
| `Namespace(chart, ns, privileged)` | Namespace | `privileged` adds the Pod Security `enforce`, `audit` and `warn` labels; used by Longhorn, OpenBao, Falco, Trivy, NetBird, the GPU device plugin, VictoriaMetrics and the OpenTelemetry collector |
| `Route(chart, name, sub, svc, port)` | HTTPRoute | `sub.<domain>` → `svc:port`, path prefix `/`, attached to the shared Gateway |
| `RouteRules` / `Backend` | HTTPRoute | Same parent and hostname with caller-supplied rules (Kubeflow, VictoriaMetrics) |
| `SecretProviderClass(chart, name, role, objects, secretName, sync...)` | SecretProviderClass | Reads `secret/<role>` from OpenBao with the Kubernetes auth role `<role>`; each `kit.Sync` mirrors one key into Secret `secretName` |
| `SecretsVolume` / `SecretsMount` | typed Volume, VolumeMount | The CSI volume at `/mnt/secrets` |
| `SecretsVolumeValues` / `SecretsMountValues` | the same, as Helm values | For charts with `extraVolumes` (n8n) |
| `SecretSync(chart, spc)` | ServiceAccount + Deployment | A pause pod that only mounts the CSI volume |

`Route` is a one-liner over `RouteRules`, which builds the HTTPRoute as a raw ApiObject because there is no generated Gateway API class:

```go
cdk8s.NewApiObject(scope, jsii.String(name+"-httproute"), &cdk8s.ApiObjectProps{
	ApiVersion: jsii.String("gateway.networking.k8s.io/v1"),
	Kind:       jsii.String("HTTPRoute"),
	Metadata:   &cdk8s.ApiObjectMetadata{Name: jsii.String(name)},
}).AddJsonPatch(cdk8s.JsonPatch_Add(jsii.String("/spec"), map[string]any{
	"parentRefs": []map[string]any{
		{"group": "gateway.networking.k8s.io", "kind": "Gateway", "name": gw.Name, "namespace": gw.Namespace},
	},
	"hostnames": []string{config.C.Host(sub)},
	"rules":     rules,
}))
```

The secret helpers encode one non-obvious rule of the Secrets Store CSI driver: a SecretProviderClass with `secretObjects` mirrors values into a Kubernetes Secret **only while some pod mounts its CSI volume**. With no `kit.Sync` entries the values exist only as files under `/mnt/secrets`. Harbor and Falco need the mirrored Secret, but neither chart can mount extra volumes, so `SecretSync` runs a pause container whose only job is the mount. Its pod template carries `reloader.stakater.com/auto: "true"`. The full secrets path is in [the secrets guide](secrets.md).

[`workloads/kit/kit_test.go`](../../workloads/kit/kit_test.go) renders each helper into a test chart and checks the result, including that the Helm-values forms match the typed forms.

### Picking a construct

The four real patterns, each with an example to copy:

| Situation | Construct | Example |
|---|---|---|
| Helm chart from an HTTP repo | `cdk8s.NewHelm` with `Repo` and `Version` from `config.HelmChart` | [`support/reloader.go`](../../workloads/support/reloader.go) |
| Helm chart from an OCI registry | `cdk8s.NewHelm` with `Chart: repo + "/name"` and no `Repo` | [`automation/n8n.go`](../../workloads/automation/n8n.go) |
| Helm chart through a generated class | `imports/<chart>`, version listed in `cdk8s.yaml` | [`registry/harbor.go`](../../workloads/registry/harbor.go) |
| Core Kubernetes kinds | `imports/k8s` | [`ai/comfyui.go`](../../workloads/ai/comfyui.go) |
| A CRD with no generated class | `cdk8s.NewApiObject` + `AddJsonPatch(JsonPatch_Add("/spec", ...))` | HTTPRoute and SecretProviderClass in `kit`, the CNPG `Cluster` in `automation/n8n.go` |

Two things about the generated Helm classes are easy to miss. The chart and its version are baked into the generated package by `cdk8s import`, so for those charts the pin lives in [`workloads/cdk8s.yaml`](../../workloads/cdk8s.yaml), not in `versions.yaml`, and changing it means re-running the import. And the `Values` field is typed only when the chart publishes a values schema. Here that is two of nine: `headlamp.HeadlampValues` and `grafana.GrafanaValues` (whose `AdditionalValues` takes everything the schema leaves out). The other seven, `HarborProps` among them, take a plain `map[string]interface{}`, so for them the class mostly buys a fixed version and a named constructor. `cdk8s.yaml` says to list a chart there only if Go code imports its package.

`imports/k8s` is the exception that pays for itself: Deployment, Service, PVC and every pod-spec field are typed, so ComfyUI's GPU toleration or a misspelled `RuntimeClassName` fails to compile rather than failing to schedule. Its import is meant to track the cluster's Kubernetes minor, as the comment in `cdk8s.yaml` says.

[`automation/n8n.go`](../../workloads/automation/n8n.go) shows the patterns side by side: a SecretProviderClass with one synced key, a raw CNPG `Cluster`, an OCI Helm chart whose values turn off the chart's own ingress and bundled PostgreSQL, and a `kit.Route`.

### The policy tests

[`workloads/policy_test.go`](../../workloads/policy_test.go) synthesizes every entry of `apps` into a temporary directory (once per test binary), parses all the YAML, and runs these checks over it:

| Test | Fails when |
|---|---|
| `TestEveryAppRendersObjects` | An entry renders nothing |
| `TestNoSecretPayloads` | A Secret has `data` or `stringData` and its file is not in [`scripts/manifest-secret-allowlist.txt`](../../scripts/manifest-secret-allowlist.txt), **or** an allowlisted file no longer renders one |
| `TestImagesPinned` | A container or init container image has no tag, or uses `:latest` (digests pass; Helm test hooks are skipped) |
| `TestHTTPRoutesUseSharedGateway` | An HTTPRoute has no parent or attaches to anything but the Gateway in `config.yml` |
| `TestSecretProviderClassRoles` | A SecretProviderClass names a role that [`scripts/openbao-setup.sh`](../../scripts/openbao-setup.sh) does not create, lives outside the role's namespace, is mounted by a pod running as the wrong ServiceAccount, or is mounted by no pod at all |
| `TestGPUPodsScheduleOnGPUNode` | A pod requesting `nvidia.com/gpu` lacks `runtimeClassName: nvidia`, the `nvidia.com/gpu.present` node selector, or the `dedicated=ai` toleration |

Because these walk rendered objects, they see what Helm charts add, not only what the Go code writes. Several also fail if they find nothing to check ("the walk is likely broken"), so a parser regression cannot pass silently.

Synthesis pulls charts over the network, so the suite skips under `go test -short`. Neither `just test` nor CI passes `-short`; both run it in full.

The allowlist only shrinks. Its header says never add an entry, and the "stale entry" half of `TestNoSecretPayloads` forces an entry out the moment the Secret it covers stops rendering. CI runs the same rule again over the final `app/` with [`scripts/manifest-secret-guard.sh`](../../scripts/manifest-secret-guard.sh), after the Kubeflow kustomize build that the Go tests cannot see.

### Deterministic output

Refactors are verified by diffing `app/` before and after, so the code avoids randomness of its own. Building a string from a Go map means sorting the keys first; `serverCfg` in [`gaming/cs2.go`](../../workloads/gaming/cs2.go) sorts convar names before writing the server config. Whole maps passed as Helm values or JSON patches serialize in a stable order and need nothing.

Some charts template random values themselves, and those files change on every synth: Harbor's generated Secrets and their `checksum/*` annotations, and the VictoriaMetrics operator's webhook certificate. [`workloads/CLAUDE.md`](../../workloads/CLAUDE.md) names these as the only expected noise; any other diff is a behaviour change.

## The February failures, against today's code

| Failure | What catches it now |
|---|---|
| n8n image tagged `latest` | Tags come from `config.ContainerImage("n8n").Tag`; `TestImagesPinned` fails on any rendered `:latest` |
| Headlamp chart with no version | Versions come from `config.HelmChart` or `cdk8s.yaml`; unknown names panic, `TestReferencedPinsExist` checks every lookup |
| Subchart rendering an unexpected webhook | Not caught by a test. The convention is to disable chart features the platform already provides (ingress, bundled databases), and to diff `app/` after any chart change |
| Synth panicking without credentials | Synthesis reads no credentials: secrets are SecretProviderClasses resolved by pods at runtime, and `TestEveryAppRendersObjects` fails if a directory comes out empty |

## Walk-through: adding an app

A hypothetical app called `example`, served at `example.<domain>`, with one OpenBao secret. The steps and files are the real ones; the app is not.

1. **Pin the image.** Add an entry under `images:` in [`config/versions.yaml`](../../config/versions.yaml), in the one-line format Renovate matches: `example: {image: ..., tag: ...}`. For a Helm chart, add it under `charts:` instead.

2. **Write the chart** in the domain package that fits, for example `workloads/management/example.go`:

   ```go
   func NewExampleChart(scope constructs.Construct, id string, namespace string) cdk8s.Chart {
   	chart := cdk8s.NewChart(scope, jsii.String(id), &cdk8s.ChartProps{Namespace: jsii.String(namespace)})
   	kit.Namespace(chart, namespace, false)
   	kit.SecretProviderClass(chart, "example-secrets", "example", []string{"API_TOKEN"}, "")
   	// k8s.NewKubeDeployment(...) with ServiceAccountName "example",
   	//   Volumes: kit.SecretsVolume("example-secrets"), VolumeMounts: kit.SecretsMount(),
   	//   Image: config.ContainerImage("example").Ref()
   	// k8s.NewKubeService(...) named "example" on port 8080
   	kit.Route(chart, "example", "example", "example", 8080)
   	return chart
   }
   ```

   With no `kit.Sync`, the token is a file at `/mnt/secrets/API_TOKEN` and no Secret object exists anywhere. Add a `kit.Sync` only if the app can read it no other way.

3. **Register it.** Append to `apps` in `main.go`: `{"example", func(a cdk8s.App) { management.NewExampleChart(a, "example-app", "example") }}`. Keep `dir` equal to the namespace.

4. **Create the OpenBao role.** Add `example:example` (namespace `example`, ServiceAccount `example`) to the `roles=` line in [`scripts/openbao-setup.sh`](../../scripts/openbao-setup.sh), and seed `secret/example` in OpenBao. `TestSecretProviderClassRoles` fails until the role exists and a pod running as that ServiceAccount mounts the volume.

5. **Synthesize and check.** `just synth` writes `app/example/`; `scripts/manifest-secret-guard.sh app` confirms no Secret payload; `just check` runs lint, both test suites (including the policy tests), the core build, synth and the docs check.

6. **Ship it** through the release branch, as described in [the GitOps guide](gitops.md). The ApplicationSet picks up the new directory on its own.

The hostname resolves on the LAN through the wildcard record; making it reachable from the internet is a separate change in `core/cloud/cloudflare.go`.

## Hands-on

All of these only read files or write under `app/` and `/tmp`:

```bash
# Every Application and the chart that builds it
grep -E '^\s*\{"' workloads/main.go

# What one app rendered, one file per object
ls app/n8n/

# Every rendered Secret that still has a payload (should match the allowlist)
scripts/manifest-secret-guard.sh app

# Which helper each chart uses
grep -rn 'kit\.' workloads --include='*.go' | grep -v _test.go | grep -v '^workloads/kit/'

# Generated Helm classes vs NewHelm call sites
cat workloads/cdk8s.yaml
grep -rln 'cdk8s.NewHelm' workloads --include='*.go'

# The policy tests alone (needs helm and network)
cd workloads && go test -run 'TestNoSecretPayloads|TestImagesPinned|TestSecretProviderClassRoles' .

# Prove a refactor changed nothing
cp -R app /tmp/app-before && just synth && diff -r /tmp/app-before app
```

## Takeaways

- A CDK8s program is a function from code to YAML. Keep it pure: no credentials, no unpinned versions, no map-order output.
- One `apps` entry is one directory is one Argo CD Application. Adding an app is a chart function plus one line.
- Use `kit` for namespaces, routes and secrets; use `imports/k8s` for your own objects, `NewHelm` for charts, and `NewApiObject` only for CRDs with no class.
- Test the rendered output, not the source. Helm charts add objects you never wrote, and only the output shows them.

---

**More in this series:** see [the index](README.md).

- [The life of one request: from a browser on the internet to a pod in my living room](packet-journey.md)
- [Cilium and NetBird in the homelab — from first principles](cilium-and-netbird.md)
- [Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles](secrets.md)
- [Distributed block storage under pressure: Longhorn from first principles](longhorn.md)
- [From PCIe to a CUDA kernel: a GPU in Kubernetes from first principles](gpu.md)
- [Desired vs live: GitOps reconciliation from first principles](gitops.md)
- **Go that prints YAML: the workloads code from first principles** (this guide)
- [Seeing inside the cluster: metrics, logs and dashboards from first principles](observability.md)
- [One wildcard certificate: TLS, ACME DNS-01 and Gateway API from first principles](tls.md)
- [An OS with no shell: Talos Linux from first principles](talos.md)
- [One login for everything: OIDC and Authentik from first principles](sso-oidc.md)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
