# Distributed block storage under pressure: Longhorn from first principles

How Longhorn turns three workers' disks into one replicated block device, and why every Longhorn outage in my homelab traced back to a layer below the volume.

In the middle of a Talos upgrade, eight Longhorn volumes went to `attaching` and stayed there. About seventeen pods sat in `ContainerCreating`. The only real clue was one line on the EngineImage: `Engine image is not fully deployed on all nodes: 4 of 7`.

That line makes no sense until you know what an engine image is, why it has to be on every node, and what "every node" means to Longhorn. This post builds that up from the bottom: block devices, iSCSI, the Longhorn engine and replicas, the Kubernetes storage objects, and then the four ways this cluster's storage has actually broken.

## First principles

### A block device is not a filesystem

A block device is the dumbest useful storage interface there is: a numbered array of fixed-size blocks. You can read block N and write block N. That is the whole contract. `/dev/sda` is one; so is a loop device or a cloud volume.

A filesystem (ext4, xfs) is a data structure written onto those blocks: inodes, directories, free-space bitmaps, a journal. It assumes it is the only writer. Two machines mounting the same ext4 block device read-write will each cache metadata, each believe it owns the free-space map, and corrupt it within minutes.

That single fact explains most of this post. Block storage is cheap to replicate and fast, but **a block device can safely be mounted read-write by one node at a time**. Kubernetes calls that `ReadWriteOnce`.

### iSCSI: SCSI commands over TCP

If the blocks live somewhere else, the kernel needs a way to send "read block N" across the network and still present a local `/dev/sdX`. iSCSI does exactly that: it wraps SCSI commands in TCP.

There are two roles:

- The **target** owns the storage and answers SCSI commands.
- The **initiator** is the client. The Linux kernel module (`iscsi_tcp`) does the data path; a userspace daemon (`iscsid`) and CLI (`iscsiadm`) handle discovery, login and session state. `iscsiadm` keeps a record per target under `/var/lib/iscsi/nodes/`.

After login, the kernel creates a normal SCSI disk. Everything above it, including the filesystem, has no idea the blocks travelled over TCP.

```text
  application
      |  read()/write()
  filesystem (ext4)
      |  block I/O
  /dev/sdX  <-- kernel SCSI disk
      |
  iscsi_tcp (initiator, kernel) <--- iscsid / iscsiadm (userspace, host)
      |  SCSI over TCP
  iSCSI target  ---> real storage
```

### Why Talos needs the iscsi-tools extension

Talos has no package manager and an immutable root filesystem. There is no `apt install open-iscsi`. The kernel modules and the `iscsid`/`iscsiadm` userspace have to be baked into the image as a system extension. That is why the base Talos schematic in this repo includes `iscsi-tools` (alongside `util-linux-tools` and `qemu-guest-agent`), and why the worker machine config loads the iSCSI modules explicitly.

Without the extension, Longhorn installs, its pods go Running, and the first volume attach fails because there is no initiator on the host.

### Longhorn: an engine in front of replicas

Longhorn's job is to make a block device that survives losing a node. It does that by splitting a volume into two kinds of process, both running inside the per-node `instance-manager` pod:

- **Replica**: stores the volume's blocks as sparse files under the node's data path (here `/var/lib/longhorn/`). One replica per node that holds a copy.
- **Engine**: one per volume, always on the node where the volume is attached (where the consuming pod runs). It is the iSCSI target for that volume, and it is the only thing that talks to the replicas.

A write goes like this:

```text
  pod on worker2 writes block 4096
        |
  /dev/longhorn/pvc-xyz (iSCSI initiator on worker2's host)
        |
  engine for pvc-xyz (instance-manager, worker2)
        |  fan out the same write to every healthy replica
   +----+-------------------+-------------------+
   v                        v                   v
  replica (worker1)   replica (worker2)   replica (worker3)
   |                        |                   |
   +-------- all ack --------+--------------------+
        |
  engine acks the write back to the filesystem
```

The engine acknowledges only after every healthy replica has the write, so any replica can take over. Reads are served from one replica. If a replica stops responding, the engine marks it failed and keeps going on the rest; Longhorn later rebuilds a fresh replica elsewhere. If the engine's node dies, the volume detaches and a new engine starts on whichever node the pod lands on next.

Note what this means for the iSCSI layer: the engine is a local iSCSI target and the initiator is on the same host. iSCSI is not carrying replication traffic between nodes; it is the bridge between Longhorn's userspace engine and the host kernel's block layer. That is why a broken initiator on one node breaks every volume that tries to attach there, regardless of where its replicas live.

### The engine image has to be everywhere

The engine and replica binaries ship as a container image, the **engine image**. Longhorn runs it as a DaemonSet (`engine-image-ei-<hash>`) whose only job is to copy the binary onto each node so instance-manager can launch it. An `EngineImage` custom resource tracks whether that copy exists on every Longhorn node, and Longhorn refuses to attach volumes until it is `deployed`.

Who counts as a Longhorn node? Any node running a `longhorn-manager` pod. The manager DaemonSet registers its node as a `nodes.longhorn.io` object. Keep that in mind.

The full set of per-node components:

| DaemonSet / pod | Does |
|---|---|
| `longhorn-manager` | Control loop per node; registers the node, schedules replicas, drives attach/detach |
| `engine-image-ei-*` | Puts the engine binary on the node |
| `instance-manager-*` | Runs engine and replica processes |
| `longhorn-csi-plugin` | The CSI node plugin kubelet talks to |

### Kubernetes on top: PV, PVC, StorageClass, CSI

Kubernetes does not know about engines or replicas. It knows four objects:

- **StorageClass**: a recipe. `provisioner: driver.longhorn.io`, plus parameters like replica count.
- **PersistentVolumeClaim**: an app's request: "10Gi, ReadWriteOnce, class longhorn".
- **PersistentVolume**: the real volume that satisfies the claim, created on demand by the provisioner.
- **CSI** (Container Storage Interface): the gRPC contract a storage vendor implements so Kubernetes can call it.

The lifecycle has three distinct steps, and they fail independently:

```text
  PVC created
     |  CSI controller: CreateVolume      -> Longhorn creates volume + replicas
  PV bound
     |  pod scheduled to node X
     |  CSI controller: ControllerPublish -> VolumeAttachment; Longhorn starts
     |                                       engine on X, iSCSI login, /dev/longhorn/...
     |  kubelet on X: NodeStage/Publish   -> format if empty, mount into the pod
  container starts
```

A PVC stuck `Pending` is a provisioning problem. A pod stuck `ContainerCreating` with a bound PVC is an attach or mount problem. Most of my incidents were the second kind.

### RWO, RWX, and the rolling-update trap

`ReadWriteOnce` means one **node** may mount the volume read-write. It follows directly from the block device rule above. `ReadWriteMany` needs a layer that arbitrates concurrent writers: for RWX, Longhorn attaches the block volume to a `share-manager` pod and serves it over NFS, and NFS handles multiple clients.

Now combine RWO with a Deployment's default `RollingUpdate` strategy. The controller creates the new pod first and only kills the old one once the new one is Ready. If the new pod lands on a different node, it needs the volume attached there, but the old pod still holds it. The new pod can never become Ready, so the old pod is never removed. Neither side moves.

```text
  old RS: pod A (worker1) ---- holds RWO volume ----+
                                                   |  attach refused:
  new RS: pod B (worker3) ---- wants same volume --+  "Multi-Attach error"
           waits for volume  -> never Ready
  Deployment waits for B Ready -> never scales A down
```

### Overprovisioning: what "full" means

Longhorn volumes are thin. A 50Gi claim with 3Gi written uses 3Gi per replica on disk. So Longhorn schedules against **promised** space, not used space, with a multiplier:

```text
  schedulable per disk = (storageMaximum - storageReserved) x overprovisioning%
```

Separately, `storage-minimal-available-percentage` sets how much of each disk's `storageMaximum` must stay actually free; below that, the disk takes no new replicas. One limit is about promises, the other about bytes on disk.

## How this homelab wires it

The cluster has three control planes and four workers. Disk sizes live in [`config/config.yml`](../../config/config.yml): 200 GiB on worker1-3, 250 GiB on the GPU worker. Longhorn does not get a dedicated disk; it shares each worker's OS disk under `/var/lib/longhorn/`.

The iSCSI layer comes from Talos. [`core/platform/talos.go`](../../core/platform/talos.go) downloads a factory image whose schematic carries the extensions, and the worker patch loads the modules and lowers the kubelet's eviction thresholds, because container images and Longhorn replicas share `/var`:

```go
// Base extensions: iscsi-tools, util-linux-tools, qemu-guest-agent.
baseTalosImage, err := DownloadImage(ctx, provider, "talos-base-image", pveNode,
    factoryURL(talos.BaseSchematic), ...)
```

```yaml
machine:
  kubelet:
    # Images and Longhorn replicas share /var, so the 15% imagefs default
    # evicts Longhorn itself before it can free space.
    extraConfig:
      evictionHard:
        nodefs.available: 10%
        imagefs.available: 10%
        ...
  kernel:
    modules:
      - name: nbd
      - name: iscsi_tcp
      - name: iscsi_generic
      - name: configfs
```

The Longhorn chart itself is [`workloads/storage/longhorn.go`](../../workloads/storage/longhorn.go), trimmed here:

```go
"defaultSettings": map[string]any{
    "defaultReplicaCount":               3,
    "defaultDataPath":                   "/var/lib/longhorn/", // Talos persistent path
    "storageOverProvisioningPercentage": 300,
    "taintToleration":                   "dedicated=ai:NoSchedule",
    "nodeDownPodDeletionPolicy":         "delete-both-statefulset-and-deployment-pod",
},
"persistence": map[string]any{"defaultClass": true, "defaultClassReplicaCount": 3},
"longhornManager": map[string]any{
    "tolerations": []map[string]any{
        {"key": "dedicated", "operator": "Equal", "value": "ai", "effect": "NoSchedule"},
    },
},
```

Three replicas across four workers means any one worker can disappear. `taintToleration` lets the components Longhorn deploys itself (engine image, instance manager, CSI plugin) run on the GPU worker, which carries a `dedicated=ai:NoSchedule` taint. `nodeDownPodDeletionPolicy` force-deletes pods on a node that went down uncleanly, so their RWO volumes can detach and the pods reschedule instead of hanging in `Terminating`.

### The capacity math

Longhorn reports each worker's disk slightly below its raw size, because `/var/lib/longhorn/` sits on Talos's EPHEMERAL partition rather than the whole disk: about 195Gi on worker1-3 and 245Gi on worker4, with nothing reserved. At 300%:

```text
  worker1-3:  195Gi x 3 = 585Gi schedulable each   -> 1755Gi
  worker4:    245Gi x 3 = 735Gi schedulable          ->  735Gi
                                                  total 2490Gi of replica promises

  3 replicas per volume -> ~830Gi of PVC capacity can be promised
  raw disk behind it    -> 830Gi total, ~276Gi of unique data at 3 replicas,
                           before the OS and container images take their share
```

The gap between 830Gi promised and roughly 276Gi actually storable is the whole bet of overprovisioning: volumes must stay mostly empty. The repo comment ties 300 to leaving room for 50Gi AI model replicas; the docs from when it was raised from 200% record that the 200% cap had no room left for them. The minimal-available setting (10% here) is the backstop. In one point-in-time snapshot (November 2026), worker1 had 247Gi scheduled against a 195Gi disk with 24Gi actually free, which is only a little above the 10% floor.

## The incidents, explained by the mechanism

### 1. Harbor: the RWO rolling-update deadlock

**Symptom.** An Argo CD sync of Harbor stalled on the new registry and jobservice pods, which could not attach volumes the old pods still held, while the old pods kept running.

**Real cause.** Exactly the trap above. Harbor's volumes were RWO behind rolling-update Deployments, so a new pod scheduled to another node waited for a volume the old pod held, and the Deployment waited for the new pod.

**Fix.** Break the cycle by hand: find the old ReplicaSet and scale it to zero, then force-delete the stuck pod if needed.

```bash
kubectl get replicasets -n harbor
kubectl scale replicaset <old-rs> -n harbor --replicas=0
```

**Prevention.** The registry and jobservice claims are now `ReadWriteMany`, so a new pod can mount the volume through the share-manager while the old one still has it. The database runs as a StatefulSet, which replaces a pod by deleting it first. Any Deployment with an RWO volume can still hit this; the general fixes are RWX, a StatefulSet, or `strategy: Recreate`.

### 2. The control-plane taint: "4 of 7"

**Symptom.** The one from the introduction: during a Talos upgrade, eight volumes stuck `attaching`, around seventeen pods in `ContainerCreating`, EngineImage at `4 of 7`, `state=deploying`.

**Real cause.** Seven is three control planes plus four workers. `longhornManager` had been given a toleration for the control-plane taint, so a manager pod ran on each control plane and registered it as a Longhorn node. Every Longhorn node needs the engine image. But the chart gives the engine-image DaemonSet only the global `taintToleration`, which did not cover the control-plane taint, so engine images ran on the four workers only. Four of seven, forever. Since Longhorn won't attach anything until the EngineImage is deployed, a scheduling detail on nodes that hold no data turned into a cluster-wide storage outage.

**Dead ends.** Setting the control-plane taint in `defaultSettings.taintToleration` was refused while volumes were attached. Patching the DaemonSet by hand was reverted by Argo CD's ApplicationSet, which is the correct outcome in a GitOps cluster.

**Fix.** Remove the control-plane toleration from `longhornManager`. Control planes hold no Longhorn disks and run no PVC-backed pods, so deregistering them costs nothing. The driver and UI keep their control-plane tolerations; those are Deployments and don't register nodes.

**Prevention.** The rule now sits as a comment next to the setting: a manager on a node means an engine image is required there. The only taint the manager tolerates is `dedicated=ai`, which `taintToleration` also gives to the engine image.

### 3. Failed DaemonSet pods after DiskPressure

**Symptom.** worker2 hit DiskPressure. After it cleared, Longhorn still showed the node with its manager pod down, and pods on it failed mounts with `driver name secrets-store.csi.k8s.io not found`.

**Real cause.** Under pressure, the kubelet rejected or evicted DaemonSet pods, which left them `Failed`. When the pressure cleared, those `Failed` pods stayed, and the DaemonSet controller was backing off before replacing them. Until it did, the node had no longhorn-manager, no Longhorn CSI plugin and no secrets-store driver, so every mount on it failed.

**Fix.**

```bash
kubectl get pods -A --field-selector=status.phase=Failed
kubectl delete pods -A --field-selector=status.phase=Failed
```

The DaemonSets recreated their pods and the node recovered within about a minute.

**Prevention.** The same shared disk is why the worker kubelet's eviction thresholds are lowered to 10%: with images and replicas on the same `/var`, the default 15% image-filesystem threshold made the kubelet evict Longhorn itself before it could free anything. Lower thresholds make pressure rarer, but after any pressure event, check for `Failed` DaemonSet pods.

### 4. Stale iSCSI records after an upgrade

**Symptom.** After a node upgrade, no Longhorn volume on that node would attach. Volumes cycled through `faulted` and retried indefinitely.

**Real cause.** One layer down, in the initiator. A newer open-iscsi can reject a parameter that its predecessor wrote into a record under `/var/lib/iscsi/nodes/`. `iscsiadm -m node` reads every record, so one unparseable file fails the whole call, the engine's frontend never starts, and Longhorn marks the volume faulted. Talos keeps `/var` across reboots, so rebooting does not help.

**Fix.** [`just longhorn-repair-iscsi`](../../justfile). For each instance-manager pod it finds the host's `iscsid` process, enters its mount and network namespaces with `nsenter` to run the host's `iscsiadm`, extracts the rejected parameter name from the error, and strips that line from the records through the `/host` bind mount:

```bash
err=$(kubectl exec -n longhorn-system "$pod" -- nsenter \
  --mount=/host/proc/"$pid"/ns/mnt --net=/host/proc/"$pid"/ns/net \
  iscsiadm -m node -o show 2>&1 >/dev/null) && break
param=$(printf '%s' "$err" \
  | sed -nE 's/.*Unknown parameter name ([A-Za-z0-9_.]+).*/\1/p' | head -1)
```

It reads the parameter name from the error instead of hard-coding it, so it keeps working if a later release rejects something else. It repeats, up to ten times per node, until `iscsiadm` parses cleanly.

**Prevention.** `just talos-upgrade` runs the repair after every node, so the fix happens before anyone sees the symptom.

## Hands-on

All read-only. Run them on your own cluster to see each layer.

**1. Is the initiator there?** On Talos:

```bash
talosctl -n <worker-ip> get extensions
talosctl -n <worker-ip> list /sys/module | grep iscsi
```

Look for `iscsi-tools` in the extensions and `iscsi_tcp` under `/sys/module` (it may be built into the kernel, so `/proc/modules` can omit it). Without both, Longhorn cannot attach anything.

**2. Is the engine image deployed everywhere it needs to be?**

```bash
kubectl get engineimages.longhorn.io -n longhorn-system
kubectl get nodes.longhorn.io -n longhorn-system
```

`STATE` should be `deployed`. Compare the Longhorn node list with the nodes that should hold storage; an extra node in that list is the "4 of 7" setup.

**3. Volume state and replica placement.**

```bash
kubectl get volumes.longhorn.io -n longhorn-system \
  -o custom-columns=NAME:.metadata.name,STATE:.status.state,ROBUSTNESS:.status.robustness,NODE:.status.currentNodeID
kubectl get replicas.longhorn.io -n longhorn-system \
  -o custom-columns=VOLUME:.spec.volumeName,NODE:.spec.nodeID,STATE:.status.currentState
```

Healthy is `attached`/`healthy`. `degraded` means a replica is missing or rebuilding. Note the engine node and the replica nodes are not always the same.

**4. Promised versus real capacity.**

```bash
kubectl get nodes.longhorn.io -n longhorn-system -o json | jq -r '
  .items[] | .metadata.name as $n | .status.diskStatus[] |
  "\($n) max=\(.storageMaximum/1073741824|floor)Gi " +
  "scheduled=\(.storageScheduled/1073741824|floor)Gi " +
  "available=\(.storageAvailable/1073741824|floor)Gi"'
```

`scheduled` above `max` is normal with overprovisioning. `available` approaching 10% of `max` (or your minimal-available setting) is the number to worry about.

**5. Who holds an RWO volume?**

```bash
kubectl get volumeattachments
kubectl get events -A --field-selector reason=FailedAttachVolume
```

A `Multi-Attach` event plus a VolumeAttachment pointing at another node is the rolling-update deadlock.

**6. Leftover pods after pressure.**

```bash
kubectl get pods -A --field-selector=status.phase=Failed
```

Anything owned by a DaemonSet in `longhorn-system` or `kube-system` is a candidate for incident 3.

## Takeaways

- A block device has one writer. RWO is that rule, and a rolling update on an RWO Deployment can deadlock by design. Use RWX, a StatefulSet or `Recreate`.
- Longhorn is an engine in front of replicas, and the engine reaches the kernel through iSCSI. A broken initiator on one node blocks every volume that attaches there, wherever its replicas live.
- Every node running `longhorn-manager` is a Longhorn node and needs the engine image. Tolerations on the manager and on the engine image have to match, or attachment stops cluster-wide.
- Overprovisioning schedules against promises. Keep an eye on real `available` space, not the scheduled total, and keep kubelet eviction from targeting storage on a shared disk.
- When storage breaks, check the layers below the volume first: extension, initiator records, DaemonSet pods, engine image.

---

**More in this series:** see [the index](README.md).

- [The life of one request: from a browser on the internet to a pod in my living room](packet-journey.md)
- [Cilium and NetBird in the homelab — from first principles](cilium-and-netbird.md)
- [Zero Secrets in git: SOPS, OpenBao and the Secrets Store CSI driver from first principles](secrets.md)
- **Distributed block storage under pressure: Longhorn from first principles** (this guide)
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
