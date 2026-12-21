# An OS with no shell: Talos Linux from first principles

Why a Kubernetes node does not need a general-purpose distro, and how Talos replaces SSH, package managers and config drift with one API and one config document.

I bumped the Talos version in my homelab, ran `talosctl upgrade` against the first node, and it refused: "install instructions are required in metal mode". Every node, every time. The cluster had been running happily for months, so nothing looked broken until the day I tried to move it forward. The fix was one line of YAML, but finding that line meant understanding what Talos actually is, and why it has no shell to poke around in when something goes wrong.

This post builds Talos up from the bottom: what a normal distro gives you, which of those parts a Kubernetes node never uses, and what Talos puts in their place.

## What a general-purpose distro gives you

A typical Ubuntu or Debian server ships with:

- A writable root filesystem, so anyone with root can change any file.
- A package manager, so the set of installed software is whatever the last `apt install` left behind.
- An init system (systemd) running dozens of units: cron, logrotate, sshd, timers, a mail transport, maybe a desktop's worth of D-Bus services.
- SSH and a shell, the universal management interface.
- Config spread over `/etc` in a hundred file formats.

Every one of those is a feature on a machine a human lives on. On a Kubernetes node, almost none of them are. The node's job is narrow: run a kernel, run containerd, run the kubelet, and for control planes run etcd and the API server as static pods. Everything else is surface area. The writable root lets nodes drift apart. The package manager lets one node quietly get a different library than its neighbours. SSH means the real configuration of the node is "whatever someone typed last March".

So the first-principles question is: if you strip a Linux node down to what Kubernetes needs, what is left, and how do you manage it without a shell?

## Layer 1: an immutable root

Talos boots from a read-only squashfs image. The root filesystem is that compressed image with any system extensions stacked on top as a read-only overlay, so it is identical on every node that runs the same version and schematic. There is nothing to `apt install` into and no `/etc` to hand-edit.

State that genuinely has to persist (etcd data, container images, kubelet state, and in my case Longhorn volume data) lives on a separate writable `/var` partition. That split is the whole idea: the OS is a replaceable artifact, and the data is the only thing that survives across versions.

```text
+--------------------------------------------+
| /var (writable, persistent)                |  etcd, images, kubelet,
|                                            |  Longhorn replicas, iSCSI records
+--------------------------------------------+
| / (read-only overlay: squashfs image       |  kernel userland, machined,
|     + one layer per extension)             |  containerd, extensions
+--------------------------------------------+
| kernel + initramfs                         |
+--------------------------------------------+
```

Why does the next layer need to exist? Because if nobody can log in and edit files, something on the node has to own its lifecycle and accept instructions from outside.

## Layer 2: machined as PID 1

On Talos, PID 1 is not systemd. It is `machined`, a Go binary written for exactly one job: bring the node up according to its machine config and keep it there. It starts a small, fixed set of services: containerd, the kubelet, `apid`, etcd and `trustd` on control planes, and a few others. You cannot add a unit file, because there is nowhere to put one.

Since machined is the thing that starts every service, it is also the thing that can restart one, reboot the node, or replace the OS image. Those operations need a way in.

## Layer 3: an API instead of a shell

That way in is `apid`, a gRPC API on every node, protected by mutual TLS. Every client presents a certificate signed by the cluster's Talos CA, and the node presents its own. There is no password, no SSH key, and no fallback login. `talosctl` is just a gRPC client: `talosctl services`, `talosctl logs kubelet`, `talosctl read /proc/mounts` and `talosctl upgrade` are all API calls.

`apid` also proxies. You point `talosctl` at one endpoint and name the target with `-n`; the endpoint forwards the call to the node you asked for. In my cluster the endpoint is always the control-plane VIP, `192.168.1.210`, and the [justfile](../../justfile) bakes that in:

```text
TALOSCTL := 'talosctl --talosconfig "$HOME/.talos/config" -e ' + VIP
```

```text
  laptop                       VIP 192.168.1.210              target node
+----------+   mTLS gRPC   +-------------------------+   +-------------------+
| talosctl | ------------> | apid on whichever CP    |-->| apid on           |
| -e VIP   |               | currently holds the VIP |   | 192.168.1.224     |
| -n .224  |               +-------------------------+   | -> machined       |
+----------+                                             +-------------------+
```

The client certificate lives in a talosconfig file. Mine is generated by Pulumi and exported as a stack output, so when `talosctl` starts rejecting certificates the fix is to regenerate the file from the stack, not to fix the node:

```bash
cd core && pulumi stack output talosconfig --show-secrets > ~/.talos/config
```

Why the next layer? An API that can only restart things is not enough. Something has to say what the node should look like in the first place.

## Layer 4: the machine config is the node

Everything about a Talos node (hostname, addresses, kernel modules, kubelet flags, which disk to install to, the cluster's PKI) is one YAML document called the machine config. There is no other place for configuration to live, so there is nothing to drift. Two nodes with the same config are the same node.

You do not write that document by hand. You generate a base from the cluster secrets and then apply patches on top. In my homelab the generation and the patches live in [`core/platform/talos.go`](../../core/platform/talos.go), a Pulumi stack in Go. There are four patches, layered by role:

```text
                 basePatch          (every node)
                /         \
         cpPatch           workerPatch       (by role)
                                \
                             gpuWorkerPatch  (worker4 only)
```

`basePatch` holds what every node shares. The CNI is `none` and kube-proxy is disabled because Cilium, installed later by the `platform` stack, does both jobs. It also sets the install disk, which will matter shortly:

```yaml
cluster:
  network:
    cni:
      name: none
  proxy:
    disabled: true
machine:
  install:
    disk: /dev/sda
```

`cpPatch` gives control planes the shared VIP and adds OIDC flags to the API server so Headlamp logins through Authentik work. `workerPatch` loads the kernel modules Longhorn needs for iSCSI and sets kubelet eviction thresholds (trimmed):

```yaml
machine:
  kubelet:
    extraConfig:
      evictionHard:
        nodefs.available: 10%
        imagefs.available: 10%
  kernel:
    modules:
      - name: nbd
      - name: iscsi_tcp
```

`gpuWorkerPatch` stacks on top of that for worker4, the node with the passed-through RTX card. It loads the NVIDIA modules and registers the node with a `dedicated=ai:NoSchedule` taint so only GPU workloads land there.

After the role patches, a small Go function, `patchTalosConfig`, sets each node's hostname and turns its first interface into a static address with a default route via the router. The node list itself (names, IPs, roles, sizes, PCIe IDs) is plain data in [`config/config.yml`](../../config/config.yml):

```yaml
cluster:
  vip: 192.168.1.210
  nodes:
    - {name: k8s-controller1, ip: 192.168.1.211, role: control, ...}
    - {name: k8s-worker4, ip: 192.168.1.224, role: worker, ..., pcie_ids: ["0000:09:00.0"]}
```

Finally, each node's finished config is pushed through the API by a `ConfigurationApply` resource:

```go
talos_machine.NewConfigurationApply(ctx, node.Name+"-config-apply", &talos_machine.ConfigurationApplyArgs{
    ClientConfiguration:       clientConfigArgs,
    MachineConfigurationInput: finalConfig,
    Node:                      nodeIP,
    Endpoint:                  dynamicEndpoint,
}, pulumi.DependsOn([]pulumi.Resource{vmRes}))
```

`dynamicEndpoint` is the address the QEMU guest agent reports, falling back to the static IP, so one stopped VM does not block a preview for the rest. After the control planes are configured, a `Bootstrap` resource initialises etcd exactly once on the first controller, and a `Kubeconfig` resource writes the kubeconfig the next stack uses.

### What happens when a patch changes

Because the config is the node, changing the config is how you change the node. But not every change lands the same way. `ConfigurationApply` does not set an apply mode, so it uses the default `auto`, and on the Talos version this cluster runs that applies every config change to the running node without rebooting it. What the change actually does then depends on who reads the setting:

| Change | Effect on running nodes |
|---|---|
| Node labels, kubelet config, API server flags, network | Applied live, or by restarting the affected service |
| `registerWithTaints` | Only when a node first registers; existing nodes keep their taints |
| Added kernel modules | Loaded live |
| Removed kernel modules, module parameters, etcd settings | Nothing until you reboot the node yourself |
| `machine.install` | Nothing until the next upgrade |
| VM cores, memory, PCIe | Nothing until a cold boot (the Proxmox VM has `RebootAfterUpdate: false`) |
| Talos image or schematic | Nothing; only new VMs use it |

The catch is that every change lands on every node the patch touches in the same `pulumi up`: a `workerPatch` edit hits all four workers at once. And the reboot-class rows fail silently: the config says one thing and the running node does another until someone reboots it. So the rule is to read the preview for which `<node>-config-apply` resources change before running `up`, and to plan a per-node `talosctl reboot` for anything that needs one.

## Layer 5: extensions, baked in rather than installed

An immutable root raises an obvious problem: Longhorn needs `iscsiadm`, Proxmox wants the QEMU guest agent, and worker4 needs NVIDIA kernel modules and the container toolkit. None of those are in stock Talos, and you cannot install them later.

The answer is system extensions, chosen at image build time. Sidero's Image Factory takes a list of extensions, hashes it into a schematic ID, and serves boot images and installer images for that schematic. I use two:

- **base**: iscsi-tools, util-linux-tools, qemu-guest-agent.
- **gpu**: everything in base, plus nvidia-container-toolkit-production and nvidia-open-gpu-kernel-modules-production.

Both schematic IDs and the Talos version are pinned in [`config/versions.yaml`](../../config/versions.yaml). Pulumi builds the download URL from them and has Proxmox fetch the image to its local datastore:

```go
factoryURL := func(schematic string) string {
    return "https://factory.talos.dev/image/" + schematic + "/" + talos.Version + "/nocloud-amd64.raw.gz"
}
```

The image only seeds a new VM's disk. In [`core/platform/proxmox.go`](../../core/platform/proxmox.go) the VM resource ignores changes to the disk's file ID, so a newer image never replaces a running node. That is deliberate, and it is why the next layer exists.

## Layer 6: upgrades are image swaps, A/B

If the root is a read-only image, upgrading the OS means writing a new image, not patching files. Talos keeps two boot slots, A and B. An upgrade pulls the installer image, writes the new OS into the inactive slot, points the bootloader at it, and reboots. `/var` is untouched. If the new version fails to boot, the old slot is still there to roll back to.

In this homelab that is the `talos-upgrade` recipe. It reads the version and the right schematic from `versions.yaml`, refuses if you pick the wrong schematic for the node (the wrong one would silently drop or add the NVIDIA extensions), asks before rebooting, and then runs:

```bash
talosctl upgrade --nodes <ip> --image "factory.talos.dev/installer/$ID:$VERSION" --drain=<true|false>
talosctl -n <controller> health --wait-timeout=10m
```

Two consequences are easy to miss. First, `just core talos up` never upgrades a running node; it only changes what new VMs boot from. Second, Kubernetes is a separate axis: the kubelet and control-plane versions are pinned in the machine config and moved with `just talos-upgrade-k8s`, not by an OS upgrade.

## The secrets resource you never want replaced

The cluster's PKI (the Talos CA, the Kubernetes CA, etcd's certificates, the bootstrap tokens) is generated once by a single Pulumi resource, `talos-secrets`. Every machine config is derived from it. If it were ever replaced, every node would get configs signed by a new CA that the running cluster does not trust.

```go
// The provider replaces the secrets (new cluster PKI) when TalosVersion
// decreases, so a version rollback must never reach pulumi up.
secrets, err := talos_machine.NewSecrets(ctx, "talos-secrets", &talos_machine.SecretsArgs{
    TalosVersion: pulumi.String(talos.Version),
}, pulumi.Protect(true))
```

`Protect(true)` makes Pulumi refuse any plan that would delete it. The VMs are protected the same way, since the control planes are etcd members. If a preview ever shows a `replace` on either, the right move is to stop.

## The incidents, explained by the mechanism

### "install instructions are required in metal mode"

**Symptom.** Every `talosctl upgrade` failed with that message, on every node.

**Real cause.** The nodes boot with `talos.platform=metal` regardless, and the metal installer refuses to upgrade a node whose machine config has no `machine.install` section. `patchTalosConfig` had been deleting that section from every generated config for months. Because `machine.install` does nothing until an upgrade (see the table above), nothing noticed until the first upgrade.

**Fix.** `basePatch` now sets `install.disk: /dev/sda` and the delete is gone. `/dev/sda` is each VM's system disk; the Longhorn iSCSI disk is never an install target. `install.image` stays unset because the recipe passes the installer image explicitly.

**Prevention.** Don't reach for the old upgrade flags. `--preserve` is a deprecated flag of the legacy `MachineService.Upgrade` path (used with `--legacy` or against nodes too old for the new API). The current `LifecycleService` path ignores it, keeps `/var`, and `talosctl` cordons and drains the node itself.

### The drain that never finishes

**Symptom.** Upgrading worker4 sat for five minutes, then `talosctl` exited. The node was left cordoned, with the new image written to the inactive slot but never booted.

**Real cause.** Pod disruption budgets. Longhorn gives each instance-manager a PDB that allows zero disruptions while a volume is attached on that node, and the n8n Postgres database is a single-instance CloudNativePG cluster whose PDB can never release its only pod. The drain cannot succeed, burns its timeout, and the reboot never happens.

**Fix.** Re-run with `drain=false` (`just talos-upgrade 192.168.1.224 gpu false`), then uncordon the node. Before each node, check where `n8n-pg-1` is running; that pod moves between workers, so whichever node hosts it needs `drain=false`.

**Prevention.** One node at a time, `just talos-health` clean between nodes, and wait for Longhorn to finish rebuilding replicas before the next reboot. An undrained reboot can sit in "rebooting" for about ten minutes on a Longhorn CSI unmount; it finishes on its own. The recipe also runs `just longhorn-repair-iscsi` afterwards, because a newer open-iscsi can reject records the older one left on the persistent `/var`, and a reboot does not clear them. That is the immutable/persistent split from layer 1 showing up in practice.

## Hands-on

These are read-only and work on any Talos cluster. Swap in your own endpoint and node IP. Avoid `talosctl get machineconfig` in anything you share; the config contains the cluster's keys.

1. **See what PID 1 is running.**
   ```bash
   talosctl -e 192.168.1.210 -n 192.168.1.221 services
   ```
   Look for a short, fixed list: machined, containerd, cri, kubelet, apid, udevd, syslogd, one `ext-*` service per extension that runs a daemon (iscsid, the QEMU agent), and etcd and trustd on control planes. No sshd, no cron.

2. **See the read-only root and the writable `/var`.**
   ```bash
   talosctl -e 192.168.1.210 -n 192.168.1.221 read /proc/mounts | grep -E ' / | /var '
   ```
   `/` is an `overlay` mounted `ro`. Its `lowerdir` list is the squashfs image (`/layers/root`) plus one layer per entry that `get extensions` lists (on a base worker, the three extensions and the schematic), which is how extensions join the root without making it writable. `/var` is a separate writable filesystem (`xfs` on `/dev/sda5` here).

3. **See which extensions are baked into the image.**
   ```bash
   talosctl -e 192.168.1.210 -n 192.168.1.224 get extensions
   ```
   A GPU node should list the NVIDIA modules and toolkit on top of the base set. If it does not, it was upgraded with the wrong schematic.

4. **Check versions across nodes.**
   ```bash
   talosctl -e 192.168.1.210 -n 192.168.1.211,192.168.1.221 version
   ```
   Server versions should match what you pinned. A mismatch is a node that missed an upgrade.

5. **Confirm overall health before touching the next node.**
   ```bash
   talosctl -e 192.168.1.210 -n 192.168.1.211 health
   ```
   It checks etcd membership, the API server, and that every node is Ready.

## Takeaways

- A Kubernetes node needs a kernel, containerd and the kubelet. Talos removes the rest, including the shell, so the only way to change a node is through its config and its API.
- The machine config is the node. Generate it from code, layer patches by role, and push it with one apply per node; drift has nowhere to live.
- Know the blast radius of a patch before `up`: it lands on every matching node at once; some changes apply live, some restart a service, and some only take effect after a reboot you schedule.
- Extensions are chosen at image build time. Keep the schematic IDs pinned next to the Talos version, and make the upgrade path refuse the wrong one.
- Upgrades swap images between A/B slots and leave `/var` alone, which is why config that only matters at upgrade time (`machine.install`) and state on `/var` (iSCSI records) are where the surprises hide.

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
- [One wildcard certificate: TLS, ACME DNS-01 and Gateway API from first principles](tls.md)
- **An OS with no shell: Talos Linux from first principles** (this guide)
- [One login for everything: OIDC and Authentik from first principles](sso-oidc.md)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
