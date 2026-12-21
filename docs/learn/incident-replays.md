# Incident replays: five homelab outages and the mechanism behind each

Five real outages from a Talos and Cilium homelab, each traced from the symptom down to the mechanism that caused it and the guard that now lives in code.

Every outage in this homelab has ended the same way: a symptom that pointed somewhere plausible, a mechanism that lived somewhere else, and a comment or a recipe in the repo so it does not happen twice. This post replays five of them as a casebook. Each case follows the same shape: the symptom, what it looked like from the outside, the hypotheses that did not hold up (where they were recorded), the mechanism built from first principles, the fix, and the prevention that now lives in code.

The cluster is Talos Linux on Proxmox with Cilium as the CNI, Gateway API on a single LoadBalancer IP (`192.168.1.220`), Longhorn for storage, and a NetBird WireGuard tunnel that carries public traffic from a small VPS ("Bifrost") into the LAN. Three of the five cases sit on that last path, which is not a coincidence.

```text
 Internet -> VPS (Traefik) -> WireGuard (NetBird) -> netbird-peer pod (wt0)
                                                          |
                                                          v
          LAN 192.168.1.0/24 <- ARP for .220 <- L2 lease holder node
                                                          |
                                                          v
                                    Cilium BPF -> Envoy -> backend pod
```

## Case 1: a Cilium restart leaves a stale L2 lease

**Symptom.** After a Cilium agent rollout, every service behind the Gateway timed out from the LAN.

**What it looked like.** TCP to `192.168.1.220` on ports 80 and 443 timed out from a laptop. The Gateway reported `Programmed=True`. One worker still held the lease `cilium-l2announce-kube-system-cilium-gateway-homelab-gateway` and kept renewing it, and `cilium-dbg shell -- db/show l2-announce` on that node listed `192.168.1.220 ens18`. From inside the cluster, the same Gateway returned 200.

**Wrong hypotheses.** Envoy looked like the obvious suspect, and `cilium status` showed `Proxy Status: 0 redirects active`, which reads like "no proxy is running". It is a red herring here: with `Envoy: external` (the standalone `cilium-envoy` DaemonSet), the Gateway listeners live in that DaemonSet and are never counted in that line. The Gateway, the routes and the backends were all fine.

**The mechanism.** A LoadBalancer IP on a flat LAN is not attached to any interface. For a laptop to send a packet to `192.168.1.220`, it first broadcasts an ARP request ("who has .220?") and some machine has to answer with its MAC address. Cilium's L2 announcement feature makes exactly one node do that, and it picks the node with a Kubernetes Lease: whichever agent holds the lease answers ARP for the IP. The other nodes stay silent, because two nodes answering would make the LAN flap between MACs.

A Lease is only a claim that the holder is alive. It says nothing about whether the holder's datapath still answers ARP. After the restart, the agent on that worker kept renewing the lease through the API server, so no other node would take over, but the part of the datapath that replies to ARP had stopped. The control plane said "I own .220"; the wire said nothing. Traffic from inside the cluster never needs ARP for `.220`, because Cilium's BPF load balancer intercepts the service IP on every node, so in-cluster requests kept working.

That split is the fingerprint: **in-cluster works, LAN times out** means L2 announcement, not the Gateway.

**Fix.** Delete the lease to force a re-election. A new holder acquires it within seconds and starts answering ARP.

```bash
kubectl delete lease -n kube-system \
  cilium-l2announce-kube-system-cilium-gateway-homelab-gateway
```

**Prevention now in code.** The repair is a recipe, [`just gateway-repair-l2`](../../justfile), so nobody has to remember the lease name during an outage. It only acts when the IP is actually unreachable:

```bash
if nc -z -w 5 "$ip" 80 2>/dev/null; then
  echo "$ip:80 reachable — nothing to do"
  exit 0
fi
echo "$ip:80 unreachable; re-electing L2 announcement"
kubectl delete lease -n kube-system "cilium-l2announce-kube-system-$svc"
```

The announcement policy itself is in [`core/platform/cilium.go`](../../core/platform/cilium.go): only workers are eligible to announce, and only on the LAN interface.

## Case 2: `NB_SKIP_SOCKET_MARK=true` kills the tunnel

**Symptom.** Every public service went dark at once. Nothing in the cluster was unhealthy.

**What it looked like.** The NetBird peer pod was running, the `wt0` WireGuard interface existed, and it carried 0 bytes in both directions.

**The mechanism.** A WireGuard peer has a chicken-and-egg problem. Once the tunnel is up, the peer wants most traffic, including traffic to networks it learns from the mesh, to go through `wt0`. But the packets that keep the tunnel itself alive, to the management server and the relay, must *not* go through the tunnel, or they would be encapsulated inside the thing they are trying to build.

On Linux, NetBird solves this with policy routing. It marks its own sockets with a firewall mark (fwmark), and an `ip rule` sends unmarked traffic to NetBird's routing table while marked traffic falls through to the normal tables. On this routing peer, the table also held a host route for the management server via the loopback device (`via 127.0.0.1 dev lo`), so ordinary traffic to that address cannot leak into the tunnel; NetBird's own marked connections are the ones allowed past it.

NetBird documents `NB_SKIP_SOCKET_MARK` as a backward-compatibility alias for `NB_USE_LEGACY_ROUTING`: it bypasses the fwmark and `ip rule` routing and falls back to the older, simpler method. On this peer that change broke the relay connection, so `wt0` was up but empty, and every public route depends on it.

**Fix.** Remove the variable from the peer and let it restart.

**Prevention now in code.** The constraint is written on the deployment itself, in [`workloads/networking/netbird_peer.go`](../../workloads/networking/netbird_peer.go):

```go
// Constraints:
//   - NB_SKIP_SOCKET_MARK must not be set: the peer relies on socket fwmark to
//     bypass the management-server host route it adds to the routing table.
```

The docs carry a danger aside on the NetBird and netbird-peer pages, and the troubleshooting entry for "`wt0` shows 0 bytes" points straight at this variable.

## Case 3: `wt0` in Cilium's device list

**Symptom.** Public traffic through the tunnel died silently.

**What it looked like.** No errors, no drops in the Cilium monitor, no policy denials. Packets went into `wt0` and nothing came out the other side.

**The mechanism.** Cilium attaches BPF programs to the traffic-control (TC) hook of each interface in its `devices` list. Most of its datapath assumes Ethernet: frames start with a 14-byte header (destination MAC, source MAC, EtherType) and the IP header follows it.

A WireGuard interface is a layer-3 device. `ip link` shows it as `NOARP` and `POINTOPOINT`: there are no MAC addresses, no ARP, and packets arrive starting directly with the IP header. Cilium's host program does have special handling for such L3 devices, so "the parser reads garbage" is too simple an explanation, and the exact drop point was never pinned down. What was observed is that with `wt0` in `devices`, tunnel traffic vanished without a single monitor event.

So the tunnel traffic reaches Cilium another way: the kernel routes it off `wt0` onto an Ethernet interface, the path Cilium's datapath is built and tested for.

**Fix.** Keep `devices` to the real NICs.

**Prevention now in code.** [`core/platform/cilium.go`](../../core/platform/cilium.go) pins the list and says why on the function itself:

```go
// devices must never include wt0: it is NOARP/POINTOPOINT, and Cilium's TC BPF
// silently drops non-Ethernet frames. The NetBird peer keeps wt0 in its pod netns
// and reaches Cilium through the pod's eth0.
...
"devices": pulumi.StringArray{
    pulumi.String("ens18"),
    pulumi.String("eth0"),
},
```

Both names are listed because nodes have carried the VirtIO NIC under predictable (`ens18`) and classic (`eth0`) naming across Talos upgrades. The same rule is repeated in the netbird-peer constraints and in the Cilium upgrade runbook, the two places someone would be when tempted to change it.

## Case 4: Longhorn manager tolerates the control-plane taint

**Symptom.** During a Talos upgrade, storage stopped working cluster-wide: 8 volumes stuck `attaching`, about 17 pods in `ContainerCreating`.

**What it looked like.** Every EngineImage reported `state=deploying` with the message `Engine image is not fully deployed on all nodes: 4 of 7`. The cluster has 3 control planes and 4 workers.

**Wrong hypotheses.** Two dead ends came first. Setting Longhorn's global `defaultSettings.taintToleration` so engine images would tolerate the control-plane taint: Longhorn refuses to change that setting while volumes are attached, and every volume was attached or trying to be. Then patching the DaemonSet or the Argo CD Application by hand: the ApplicationSet re-templated it straight back, as GitOps is meant to.

**The mechanism.** Longhorn has its own idea of which nodes exist. Every node that runs a `longhorn-manager` pod registers as a `nodes.longhorn.io` object, and Longhorn requires the engine image to be deployed on every registered node before it considers the engine image ready. No ready engine image, no volume attachment.

Someone had given `longhornManager.tolerations` the control-plane toleration, so managers ran on all 7 nodes. Engine-image DaemonSets, however, get only the global `taintToleration` (empty at the time), so they ran on the 4 workers. Seven registered nodes, four engine images: the "4 of 7" is the whole story. Two components that should agree on the node set took their tolerations from two different places.

Control planes hold no Longhorn disks and run no PVC-backed pods, so there was never a reason for a manager there.

**Fix.** Drop the control-plane toleration from `longhornManager`. The `longhornDriver` and `longhornUI` tolerations are harmless, because those are Deployments and do not register Longhorn nodes.

**Prevention now in code.** [`workloads/storage/longhorn.go`](../../workloads/storage/longhorn.go) keeps only the GPU worker's toleration, with the reason next to it:

```go
// longhorn-manager must not tolerate the control-plane taint: a manager pod
// registers its node as a Longhorn node, and every registered node needs an
// engine image. Engine-image DaemonSets get no tolerations, so control planes
// would leave EngineImages stuck "deploying" and block volume attachment.
// The GPU worker's dedicated=ai taint is the exception: taintToleration
// above gives engine images the matching toleration.
"longhornManager": map[string]any{
    "tolerations": []map[string]any{
        {"key": "dedicated", "operator": "Equal", "value": "ai", "effect": "NoSchedule"},
    },
```

The GPU worker is the interesting exception: it is tainted `dedicated=ai`, and both the manager and the engine images tolerate that taint, so the two node sets still match.

## Case 5: a hostNetwork peer on the lease-holder node

**Symptom.** After a power outage, every public service timed out. Gatus showed every in-cluster app red.

**What it looked like.** Every pod was Running and healthy. Requests from the VPS through the tunnel hung. On the node running the NetBird peer, `/proc/net/arp` had an incomplete entry for the Gateway IP: flags `0x0`, MAC `00:00:00:00:00:00`.

**The mechanism.** At the time, `netbird-peer-0` ran with `hostNetwork: true`, so `wt0` lived in the node's own network namespace. Traffic arriving from the VPS left the node through the kernel's normal routing, out `ens18`, toward `192.168.1.220`. To put that packet on the wire the kernel needs the MAC for `.220`, so it sends an ARP request and waits for some other machine to answer.

That works on any node except one: the L2 lease holder. That node is the one that is supposed to answer ARP for `.220`, but its own kernel's ARP request never gets an answer. `.220` is not assigned to any local interface, so the kernel asks the LAN who has it. Cilium's ARP responder runs on the interface's ingress path, so it answers requests arriving from other machines, not the one leaving the node; no other node answers, and no reply ever arrives. The ARP entry stays incomplete and every forwarded packet is dropped. After the power outage the scheduler happened to put the peer and the lease on the same worker.

Running the peer in its own pod network namespace removes the dependency on ARP entirely. Forwarded traffic leaves through the pod's `eth0`, which is a Cilium endpoint, and Cilium's BPF service load balancer translates `.220` on whichever node the pod is on. No node ever needs to ARP for the Gateway IP from the inside.

**Fix.** Move the peer out of `hostNetwork`. NAT for forwarded traffic is done by NetBird's own route masquerade; an init-container `MASQUERADE` rule remains as a fallback. Verified afterwards with the peer and the lease both on the same worker and every Gatus check green.

**Prevention now in code.** The doc comment in [`workloads/networking/netbird_peer.go`](../../workloads/networking/netbird_peer.go) states the rule:

```go
// The peer joins the WireGuard mesh with the Bifrost VPS and advertises the
// cluster LAN subnet. Traffic from Bifrost arrives on wt0 in the pod's own network
// namespace and leaves through the pod's eth0, where Cilium load-balances it like
// any pod traffic. It must not use hostNetwork: on the node holding the Gateway's
// L2 lease, the host cannot ARP-resolve the LoadBalancer IP it announces itself.
```

If the two ever collide again, the quick check is to compare the lease holder with the peer's node:

```bash
kubectl -n kube-system get lease \
  cilium-l2announce-kube-system-cilium-gateway-homelab-gateway \
  -o jsonpath='{.spec.holderIdentity}'
kubectl -n netbird get pod netbird-peer-0 -o wide
```

## Patterns across all five

**Silent failures are the expensive ones.** Cases 1, 2, 3 and 5 produced no error anywhere. The lease kept renewing, `wt0` existed, the BPF drop emitted no event, the ARP entry just stayed incomplete. In each case the useful signal was a *difference*: in-cluster versus LAN, bytes on `wt0` versus zero, peer node versus lease node. When nothing is logging an error, look for two vantage points that disagree.

**Two owners of one decision.** Case 4 is two components taking their node set from two settings. Case 5 is two features, the hostNetwork peer and the L2 announcement, each assuming the other lived on a different node. The repo has a third example in its Cilium config: two controllers owning the Gateway TLS secret copy once burned through Let's Encrypt's duplicate-certificate limit. When one fact is decided in two places, they will eventually disagree.

**A lease proves liveness of the holder, not of the service.** Case 1 is a holder that renewed perfectly while doing nothing useful. Case 5 is a holder doing its job correctly and still being the one node that could not use it. Leases are a good election primitive, but a renewal loop only proves that one goroutine can reach the API server.

**Layer mismatches hide well.** Case 3 is an Ethernet-oriented datapath attached to a layer-3 interface. Case 2 is a routing rule that only works together with a socket mark. Case 5 is ARP, a layer-2 protocol, being asked to resolve an IP that the local host announces itself. In each, the configuration was valid on its own terms; it only failed in combination with a layer below.

**Put the rule where the mistake would be made.** Every case ended with a comment on the exact field someone would edit (`devices`, `longhornManager.tolerations`, `hostNetwork`, the peer's env) or with a `just` recipe for the repair. A runbook in a separate page is read after the outage; a comment on the field is read before it.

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
- [An OS with no shell: Talos Linux from first principles](talos.md)
- [One login for everything: OIDC and Authentik from first principles](sso-oidc.md)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- **Incident replays: five homelab outages and the mechanism behind each** (this guide)
