# From PCIe to a CUDA kernel: a GPU in Kubernetes from first principles

Every layer between an external RTX 5070 Ti and a CUDA kernel in a Kubernetes pod, built up one concept at a time from PCIe to the scheduler.

After a power cut, every node in my cluster came back except one. The Proxmox task log for the GPU worker said `TASK ERROR: no PCI device found for '0000:09:00.0'`, and the VM never started. Nothing was wrong with Kubernetes, Talos or the NVIDIA stack. The graphics card lives in an external USB4 enclosure, the enclosure had stayed off when power returned, and so the PCIe device the VM was configured to own simply did not exist.

That failure is a good place to start, because it sits at the very bottom of a tall stack. Between the card and a CUDA kernel running in a pod there are at least eight layers, and several of them have failed on me in their own quiet way. The repo's docs cover the setup steps. This one is about the mechanism: what each layer does, and why the next one has to exist.

## First principles

### 1. PCIe: the card is a set of memory windows

A GPU is a PCIe device. To the CPU it looks like an address on a bus (`0000:09:00.0` is domain, bus, device, function) plus a few BARs (Base Address Registers): windows of physical address space that map onto the card's registers and memory. The driver talks to the card by reading and writing those windows. The card talks back by DMA, writing directly into host RAM.

Thunderbolt and USB4 do not change this model. They tunnel PCIe over a cable, so the card appears behind a chain of PCIe bridges. In my case the card sits behind a Thunderbolt 3 add-in card, and bus `09` falls inside the range of bus numbers the Thunderbolt downstream port reserves. The catch is that the device exists only while the tunnel is up: the enclosure must have power and the link must be established before bus `09` holds anything.

```text
CPU / root complex
  └─ Thunderbolt 3 add-in card (PCIe bridge, downstream buses 07-24)
       └─ cable, PCIe tunnelled
            └─ USB4 eGPU enclosure
                 └─ RTX 5070 Ti  0000:09:00.0  (BARs, DMA)
```

### 2. IOMMU and VFIO: handing the card to a VM

The cluster nodes are VMs, so the card has to cross a virtualization boundary. Two problems appear immediately.

First, DMA. The card writes to physical addresses. A guest only knows its own guest-physical addresses, which do not match the host's. If the card wrote to the guest's idea of an address, it would scribble over some unrelated part of host memory. The IOMMU fixes this: it is an MMU for devices, translating each DMA address through a per-device page table. The hypervisor programs that table so the card's view of memory is exactly the guest's RAM and nothing else.

Second, ownership. The host kernel must not drive the card while a guest does. VFIO is the Linux framework for this: the host binds the device to `vfio-pci`, a stub driver whose only job is to expose the device safely to userspace (QEMU), with the IOMMU enforcing isolation. The unit of isolation is the IOMMU group; everything in a group goes to the guest together.

Proxmox wraps this as a `hostpci` entry. In this repo the VM is built by Pulumi in [`core/platform/proxmox.go`](../../core/platform/proxmox.go):

```go
hostpcis = append(hostpcis, proxmoxve.VmLegacyHostpciArgs{
    Device: pulumi.String(fmt.Sprintf("hostpci%d", i)),
    Pcie:   pulumi.Bool(true),
    Id:     pulumi.String(pcieID),
    // Compute-only GPU; primary-VGA mode adds BAR constraints that conflict
    // with large memory allocations.
    Xvga: pulumi.Bool(false),
})
```

`Pcie: true` presents the card on a PCIe port of the q35 machine type instead of legacy PCI. `Xvga: false` keeps it from being the guest's primary display: the card is compute-only, and primary-VGA mode adds BAR constraints that conflict with large memory allocations. The PCI address comes from [`config/config.yml`](../../config/config.yml):

```yaml
# GPU passthrough needs a cold boot; the balloon floor keeps CUDA-pinned memory resident.
- {name: k8s-worker4, ip: 192.168.1.224, role: worker, cores: 8, memory: 16384, ..., pcie_ids: ["0000:09:00.0"]}
```

Note the cold-boot requirement: a changed passthrough device takes effect only when the VM is fully stopped and started. The Proxmox resource also sets `RebootAfterUpdate: false`, so a config update never restarts VMs itself; nodes reboot through `talosctl`, one at a time.

### 3. The kernel driver: making the card a device

Inside the guest the card is now an ordinary PCIe device with no driver. The NVIDIA kernel driver is several modules, each with a job:

| Module | Role |
|---|---|
| `nvidia` | Core driver: owns the BARs, interrupts, and creates `/dev/nvidia0` and `/dev/nvidiactl` |
| `nvidia_uvm` | Unified memory; CUDA needs `/dev/nvidia-uvm` to allocate and migrate memory |
| `nvidia_modeset`, `nvidia_drm` | Display and DRM integration |

Talos has no package manager and an immutable root filesystem, so you cannot `apt install` a driver. Kernel modules arrive as **system extensions** baked into the boot image by the Talos Image Factory. The repo builds two images, a base one and a GPU one, from two schematics ([`core/platform/talos.go`](../../core/platform/talos.go)):

```go
// GPU image: the base extensions plus nvidia-container-toolkit-production and
// nvidia-open-gpu-kernel-modules-production.
```

Shipping the modules is not the same as loading them. The GPU node gets a machine config patch that asks Talos to load them at boot:

```yaml
machine:
  kernel:
    modules:
      - name: nvidia
      - name: nvidia_uvm
      - name: nvidia_drm
      - name: nvidia_modeset
```

If the node boots the base image instead of the GPU schematic, these modules do not exist, NVML cannot initialize, and everything above fails.

### 4. Userspace libraries and CUDA: three different things called "the driver"

People say "CUDA" for three separate layers, and the confusion causes most GPU-in-container bugs:

```text
your code / PyTorch kernels    compiled for specific GPU architectures (sm_XX)
CUDA runtime (libcudart)       ships INSIDE the container image
---------------------------------------------------------------- container boundary
driver libs (libcuda, libnvidia-ml)   must match the kernel driver exactly -> from the HOST
kernel modules (nvidia.ko, ...)       on the host (Talos extension)
```

The kernel module and `libcuda.so` are a matched pair: the library speaks a private ioctl protocol to the module, and a mismatch fails. That is why the driver libraries cannot be baked into application images. They must come from the host at container start. The CUDA runtime and the framework's compiled kernels, on the other hand, belong to the application and ship in its image.

NVML (`libnvidia-ml.so`) is the management library behind `nvidia-smi`. The device plugin and DCGM exporter both use it to enumerate and monitor the card.

### 5. The container runtime hook: getting host bits into a container

A container is a set of namespaces with its own root filesystem. By default it sees none of `/dev/nvidia*` and none of the host's driver libraries. Something has to inject them, per container, at creation time.

That something is the NVIDIA Container Toolkit. It provides `nvidia-container-runtime`, a thin wrapper around runc. When containerd creates a container through it, the wrapper reads `NVIDIA_VISIBLE_DEVICES` from the container's environment and, before the process starts, bind-mounts the selected device nodes and the matching driver libraries into the container's root filesystem.

In containerd this wrapper is registered as a separate runtime handler called `nvidia`. On Talos, the `nvidia-container-toolkit-production` extension registers it in containerd's config itself, which is why the repo's Talos patch says nothing about containerd.

Kubernetes picks a handler per pod through a `RuntimeClass`. The repo creates one in [`workloads/hardware/nvidia_gpu_operator.go`](../../workloads/hardware/nvidia_gpu_operator.go):

```go
// Every GPU pod needs this RuntimeClass. Talos keeps the NVIDIA libs on a
// squashfs that hostPath cannot mount, so only the nvidia-container-runtime
// hook can inject them; plain runc ignores NVIDIA_VISIBLE_DEVICES.
k8s.NewKubeRuntimeClass(chart, jsii.String("nvidia-runtime-class"), &k8s.KubeRuntimeClassProps{
    Metadata: &k8s.ObjectMeta{Name: jsii.String("nvidia")},
    Handler:  jsii.String("nvidia"),
})
```

On a typical distro you might make `nvidia` containerd's default runtime and never think about this. Here it is not the default, so a pod without `runtimeClassName: nvidia` runs under plain runc.

### 6. The device plugin: telling the scheduler the card exists

The kubelet knows CPU and memory natively. It knows nothing about GPUs. The device plugin API is how it learns: a plugin registers with the kubelet over a Unix socket, lists device IDs, and is called back with `Allocate` when a container is assigned some of them. The kubelet then reports the count as an **extended resource** on the node, here `nvidia.com/gpu`.

Extended resources are deliberately simple: whole integers, requested in `limits`, never overcommitted. The scheduler treats them as counters and nothing more.

The repo runs the standalone NVIDIA device plugin, not the full GPU Operator, because on Talos the driver and toolkit already come from extensions and the operator's validator fails on Talos library paths. Two settings exist only because of Talos's non-standard layout:

```yaml
flags:
  deviceDiscoveryStrategy: nvml     # "auto" probes standard paths Talos lacks
  plugin:
    deviceListStrategy: envvar      # CDI hostPath mounts fail on Talos paths
```

`deviceListStrategy: envvar` is the important link. The plugin's answer to `Allocate` is an environment variable, `NVIDIA_VISIBLE_DEVICES=<id>`, added to the container. It is a message addressed to the runtime hook in step 5. Nothing else reads it.

Node Feature Discovery and GPU Feature Discovery ride along, labelling the node with `nvidia.com/gpu.present=true` and product details so pods can select it.

### 7. Time-slicing: one card, five tickets

One physical card with an extended resource count of 1 would let exactly one pod use it. Time-slicing makes the plugin advertise each physical GPU several times:

```yaml
sharing:
  timeSlicing:
    resources:
    - name: nvidia.com/gpu
      replicas: 5
```

The node now shows `nvidia.com/gpu: 5`. Five pods can each hold one unit: Ollama, ComfyUI, a notebook, a training job and a Katib trial. All five get the same physical card, and the GPU's own scheduler switches contexts between them.

What time-slicing does **not** do is partition anything. There is no memory limit per slice and no fault isolation. Every slice sees the full 16 GB, and they all draw from that one pool. The repo's docs spell out the consequence: ComfyUI keeps its model resident in VRAM after a run, and with it running, Ollama fails to load a model. The error appears on the Ollama side, not on the process holding the memory. That is why ComfyUI ships scaled to zero and is switched on only when needed. Real partitioning needs MIG, which consumer cards do not have.

### 8. Scheduling: keeping the right pods on the GPU node

The GPU worker should run GPU work and little else. Two mechanisms do opposite halves of that job:

- A **taint** (`dedicated=ai:NoSchedule`) on the node repels every pod that lacks a matching toleration.
- A **nodeSelector** (`nvidia.com/gpu.present: "true"`) on GPU pods pulls them to the node.

Neither is enough alone. A toleration only permits a pod onto the node; it does not attract it. A selector attracts, but the taint still rejects the pod unless it tolerates it. The result is the pod spec every GPU workload in the repo carries, from [`docs/.../hardware/gpu.md`](../../docs/src/content/docs/hardware/gpu.md):

```yaml
runtimeClassName: nvidia
nodeSelector:
  nvidia.com/gpu.present: "true"
tolerations:
  - {key: dedicated, operator: Equal, value: ai, effect: NoSchedule}
resources:
  limits:
    nvidia.com/gpu: 1
```

A unit test in [`workloads/policy_test.go`](../../workloads/policy_test.go) walks every rendered manifest and fails if a pod requests `nvidia.com/gpu` without all three of `runtimeClassName`, the selector and the toleration.

### 9. Compute capability: the last mile

With all of that working, a CUDA kernel can still refuse to run. GPU machine code (SASS) is compiled for a specific architecture, its compute capability. The RTX 5070 Ti is Blackwell, `sm_120`, and code for it needs a CUDA 12.8 or newer toolchain. A binary containing only kernels for older architectures, and no PTX the driver can JIT-compile, fails with:

```text
no kernel image is available for execution on the device
```

When the card was new, the stable PyTorch wheels in the Kubeflow notebook images shipped no `sm_120` kernels. The fix was the nightly `cu128` wheel:

```bash
pip install --pre torch torchvision --index-url https://download.pytorch.org/whl/nightly/cu128 --force-reinstall
```

The same constraint drives image choices elsewhere: ComfyUI's image has to be a CUDA 12.8+ build, because anything older cannot target the card.

## The whole path

```text
eGPU enclosure powered, Thunderbolt link up       -> 0000:09:00.0 exists on host
Proxmox hostpci + vfio-pci + IOMMU                -> card appears inside the VM
Talos GPU schematic + kernel.modules              -> /dev/nvidia*, NVML works
device plugin (NVML, time-slicing x5)             -> node allocatable nvidia.com/gpu: 5
scheduler: selector + toleration + limit          -> pod lands on k8s-worker4
plugin Allocate                                   -> NVIDIA_VISIBLE_DEVICES=<id>
runtimeClassName: nvidia -> nvidia-container-runtime -> devices + libcuda mounted
CUDA runtime in image, kernels built for sm_120   -> kernel runs
```

## The incidents, through the mechanism

### The enclosure stayed off

- **Symptom:** after a power outage, the GPU VM fails to start with `no PCI device found for '0000:09:00.0'`.
- **Real cause:** layer 1. The enclosure simply did not power back on, so the tunnel never came up and bus `09` stayed empty. `boltctl list` showed the device as `disconnected`. Thunderbolt authorization is not a suspect here: security on the host is `none` and the enclosure is already enrolled.
- **Fix:** power the enclosure, confirm the card is on the bus, start the VM.
- **Prevention:** when the GPU worker is down after an outage, check the bottom layer first: `boltctl list` and `lspci -nn | grep 10de` on the Proxmox host before touching anything in the cluster.

### CUDA sees no device, but the pod has a GPU

- **Symptom:** the pod schedules on the GPU node, holds `nvidia.com/gpu: 1`, and `nvidia-smi` or PyTorch reports no driver.
- **Real cause:** layers 5 and 6 are both doing their job, but the pod skipped the runtime class. The plugin set `NVIDIA_VISIBLE_DEVICES`, plain runc ignored it, and no device nodes or libraries were mounted. The scheduler has no idea this happened, because to it the GPU is only a counter.
- **Fix:** `runtimeClassName: nvidia` on every GPU pod, Kubeflow notebooks included.
- **Prevention:** the policy test above, so a missing runtime class fails `just check` instead of failing quietly at runtime.

### The taint that never applied

- **Symptom:** ordinary pods drifted onto the GPU worker, even though its Talos config declared the taint.
- **Real cause:** layer 8, plus an admission controller. The config used Talos's `machine.nodeTaints`, which applies taints to the node using the node's own credentials. The **NodeRestriction** admission plugin limits what a kubelet may change on its own Node object, and changing its taints on update is forbidden: otherwise a compromised node could remove or modify its taints to steer workloads it should not get onto itself. So the request was rejected and the taint never landed ([siderolabs/talos#13443](https://github.com/siderolabs/talos/issues/13443)).
- **Fix:** two pieces. NodeRestriction allows taints when the kubelet first creates its Node object, so the GPU patch now uses the kubelet's `registerWithTaints`:

  ```yaml
  machine:
    kubelet:
      extraConfig:
        registerWithTaints:
          - {key: dedicated, value: ai, effect: NoSchedule}
  ```

  That only covers first registration, and the node already existed. So the platform Pulumi stack also applies the taint to the live node with a `NodePatch` in [`core/platform/nodes.go`](../../core/platform/nodes.go), using the cluster-admin credentials that NodeRestriction does not apply to. It force-applies, because `spec.taints` is an atomic list the node controller also writes when it cordons a node or marks it NotReady.
- **Prevention:** the repo's Talos skill now says never to use `machine.nodeTaints`.

## Hands-on

These are read-only and work on any similar cluster.

1. **On the hypervisor, is the card on the bus?**
   ```bash
   lspci -nn | grep 10de     # 10de is NVIDIA's PCI vendor ID
   boltctl list              # Thunderbolt only: look for "connected" / "authorized"
   ```
   No `10de` line means nothing above this layer can work.

2. **On a Talos node, are the extensions and modules there?**
   ```bash
   talosctl get extensions --nodes 192.168.1.224
   talosctl read /proc/modules --nodes 192.168.1.224 | grep nvidia
   ```
   Look for both NVIDIA extensions, and for `nvidia`, `nvidia_uvm`, `nvidia_drm` and `nvidia_modeset` in the loaded module list.

3. **Does the node advertise GPUs, and how many?**
   ```bash
   kubectl get node k8s-worker4 -o jsonpath='{.status.allocatable.nvidia\.com/gpu}{"\n"}'
   ```
   With time-slicing at 5, expect `5`, not `1`.

4. **Is the taint actually on the node, not just in config?**
   ```bash
   kubectl get node k8s-worker4 -o jsonpath='{.spec.taints}{"\n"}'
   ```
   You want `{"effect":"NoSchedule","key":"dedicated","value":"ai"}`. An empty result means a declared taint never landed.

5. **Does the runtime handler exist, and do GPU pods use it?**
   ```bash
   kubectl get runtimeclass
   kubectl get pods -A -o jsonpath='{range .items[?(@.spec.runtimeClassName=="nvidia")]}{.metadata.namespace}/{.metadata.name}{"\n"}{end}'
   ```
   Any pod requesting `nvidia.com/gpu` that is missing from the second list will not see the card.

6. **Inside a running GPU pod, what does the process see?**
   ```bash
   kubectl exec -n <ns> <gpu-pod> -- nvidia-smi
   ```
   Look at the memory usage against the card's 16 GB total: every slice draws from that one pool, so this is where you see who is holding VRAM.

## Takeaways

- A GPU in Kubernetes is a chain of independent layers: PCIe link, passthrough, kernel modules, host libraries, runtime hook, device plugin, scheduler, and the compiled kernels. Debug from the bottom up.
- `nvidia.com/gpu` is a counter, not a device. The device reaches the container only through the runtime hook, so `runtimeClassName: nvidia` is as essential as the resource limit when `nvidia` is not the default runtime.
- Time-slicing shares GPU time, not VRAM. Five slices are five tickets to the same 16 GB, and the process that fails is often not the one holding the memory.
- Taints need tolerations and selectors together, and a kubelet cannot change its own node's taints after registration. Use `registerWithTaints` for new nodes and an admin-side patch for existing ones.
- With external GPUs, the first question after any outage is whether the card is on the PCIe bus at all.

---

**More in this series:** see [the index](README.md).

- [The life of one request: from a browser on the internet to a pod in my living room](packet-journey.md)
- [Cilium and NetBird in the homelab — from first principles](cilium-and-netbird.md)
- [Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles](secrets.md)
- [Distributed block storage under pressure: Longhorn from first principles](longhorn.md)
- **From PCIe to a CUDA kernel: a GPU in Kubernetes from first principles** (this guide)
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
