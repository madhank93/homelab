# Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles

How a three-node Talos control plane stays available, what the shared VIP does and does not do, and how a controller can keep running on a watch that quietly stopped delivering events.

After a Kubernetes control-plane upgrade, I added a new HTTPRoute for `open-webui`. Every existing route kept working, but the new hostname returned 404. The route had no `status.parents` at all, not even a rejection. The Gateway reported `attachedRoutes=15` while the cluster held 16 routes, and the Cilium operator's logs said nothing about gateways or routes. Nothing was crashing. The controller responsible for the route simply had not heard about it.

Explaining that needs the whole stack: what the control plane is made of, why it runs three copies, how a single address fronts them, and how every controller in the cluster learns about changes. This post builds that up one layer at a time.

## The control plane is two kinds of thing

A Kubernetes control plane looks like one service from the outside, but it is a few processes with very different properties.

- **kube-apiserver** is stateless. It validates requests, runs admission, and reads and writes etcd. You can run as many copies as you like, and any copy can answer any request.
- **etcd** is the state. Every object in the cluster lives there as a key. It is the only component that has to agree with itself.
- **kube-controller-manager** and **kube-scheduler** are control loops. They read the desired state through the API server and act on it. Running two active copies would be harmful: two schedulers could bind the same pod twice, two replica-set controllers could both create the missing pod.

So the three components need three different HA strategies:

```text
                 HA strategy
kube-apiserver   run N copies, all active        (stateless)
etcd             run N members, agree via Raft    (stateful)
controllers      run N copies, one active leader  (leader election)
```

The rest of this post takes them in order of dependency: etcd first, because everything else is built on it.

## etcd, Raft and quorum math

etcd replicates its data with the Raft consensus algorithm. Raft elects one member as leader; every write goes to the leader, which appends it to its log and sends it to the followers. A write is committed only once a **majority** of members (a quorum) has it on disk. Leaders are also elected by majority vote.

The majority rule is the whole point. Any two majorities of the same set overlap in at least one member, so the majority that elects a new leader always includes someone holding every committed write, and Raft only lets a candidate win if its log is at least as up to date as each voter's. The new leader therefore has every committed write. That is what prevents two halves of a split cluster from both accepting writes and diverging.

The cost is that you need a majority alive to make progress:

```text
members  quorum  failures tolerated
   1        1           0
   2        2           0
   3        2           1
   4        3           1
   5        3           2
```

Two observations fall out of this table:

- **Two members is worse than one.** Quorum for two is two, so losing either member stops writes. You have doubled the number of machines that can take the cluster down without gaining any tolerance.
- **Four is no better than three.** Quorum rises to three, so you still tolerate only one failure, and every write now waits on one more acknowledgment.

Odd numbers are the only sizes that buy anything. Three tolerates one failure, five tolerates two. For a homelab on a single Proxmox host, three is the right number: it survives a control-plane VM being rebooted or wedged, and a host failure takes everything down regardless of member count.

What does losing quorum look like? Reads that need linearizability and all writes block. The API server cannot persist anything, so no pod can be created, no lease renewed. Running workloads keep running, because kubelet does not need the API server to keep existing containers alive.

## Three API servers, and the client's problem

The API servers are stateless, so all three can be active. That creates a new problem for clients. A kubeconfig, a kubelet and the Cilium agent each want one URL. If that URL is `192.168.1.211`, the cluster is only as available as `k8s-controller1`.

The usual answers are a load balancer in front of the API servers (HAProxy plus keepalived, a cloud LB) or a floating address that moves between them. Talos ships the second as a built-in feature.

## The Talos shared VIP

The VIP is an extra IP address, `192.168.1.210`, that exactly one control plane holds at a time. The holder adds it to its interface and answers ARP for it, so the LAN delivers packets for `.210` to that node's MAC address. When the holder goes away, another control plane claims the address and sends gratuitous ARP so neighbours update their caches.

Two properties matter.

**The election runs through etcd.** The control planes campaign for the VIP with an etcd election, and there is only one owner at a time. A node whose etcd session cannot be renewed loses its claim, so the VIP follows the working etcd cluster. It also means the VIP does not come up until the cluster is bootstrapped, and it is unavailable while etcd has no quorum. For the same reason Talos advises against using the VIP as the Talos API endpoint: you could not reach the Talos API to recover etcd.

**It is failover, not load balancing.** All API traffic sent to `.210` lands on one node. The other two API servers are running and healthy, but they only receive traffic sent to their own addresses. For a cluster this size the API server load is small, so concentrating it on one node costs nothing. If you need spreading, that is a load balancer's job. (Talos also runs KubePrism, a small per-node TCP load balancer on `127.0.0.1:7445` for host-level clients such as kubelet. Its endpoint list is the VIP plus each control plane's address; it skips unhealthy endpoints and prefers the lowest-latency one.)

```text
            LAN 192.168.1.0/24
                    |
   who-has 192.168.1.210? --> answered by the current holder only
                    |
  +-----------------+-----------------+-----------------+
  | k8s-controller1 | k8s-controller2 | k8s-controller3 |
  |   .211          |   .212          |   .213          |
  |   + .210 (VIP)  |                 |                 |
  | apiserver       | apiserver       | apiserver       |
  | etcd  <---------+---- Raft -------+---------> etcd  |
  +-----------------+-----------------+-----------------+
  workers .221 - .224 and laptop kubectl --> https://192.168.1.210:6443
```

### How this homelab wires it

The address lives in [`config/config.yml`](../../config/config.yml):

```yaml
cluster:
  name: talos-cluster
  vip: 192.168.1.210
```

The control-plane machine patch in [`core/platform/talos.go`](../../core/platform/talos.go) attaches it to the physical NIC. Workers get the same interface block without `vip`:

```go
cpPatch := fmt.Sprintf(`machine:
  network:
    interfaces:
      - deviceSelector:
          physical: true
        dhcp: true
        vip:
          ip: %s
...`, cl.VIP, ...)
```

Every client is pointed at the VIP. The cluster endpoint baked into all machine configs is `"https://" + cl.VIP + ":6443"`, and the generated talosconfig and kubeconfig use the VIP as their endpoint. Cilium is told the same in [`core/platform/cilium.go`](../../core/platform/cilium.go), because it replaces kube-proxy and therefore cannot rely on the `kubernetes` ClusterIP Service to find the API server:

```go
"k8sServiceHost": pulumi.String(config.C.Cluster.VIP),
"k8sServicePort": pulumi.Int(6443),
```

At the time of writing `k8s-controller1` holds it (a point-in-time snapshot; the holder moves):

```text
$ talosctl get addresses --nodes 192.168.1.211,192.168.1.212,192.168.1.213 | grep 210
192.168.1.211   network   AddressStatus   ens18/192.168.1.210/32   ...
```

When the holder shuts down gracefully, the address moves almost instantly. When it dies suddenly, Talos waits out the etcd election timeout so two nodes never advertise the address at once, and failover typically takes up to a minute. Until then new connections to `.210` fail. Requests that were in flight to the old holder fail. Long-lived connections, including watches, are broken and have to be re-established. Keep that last point in mind.

## Leader election with Leases

Controllers need exactly one active copy. Kubernetes solves this with an ordinary API object, the `Lease` in `coordination.k8s.io`. A Lease has a `holderIdentity`, a `leaseDurationSeconds` and a `renewTime`. The protocol is:

1. Every candidate tries to update the Lease to name itself as holder.
2. The update carries the object's `resourceVersion`, so it is a compare-and-swap. If two candidates race, etcd accepts one write and the other gets a conflict.
3. The winner renews `renewTime` periodically. The others re-read the Lease on a retry interval and wait.
4. If the holder stops renewing for longer than the lease duration, a standby takes over.

The safety of the whole scheme rests on the compare-and-swap, and that rests on etcd's single ordered history. Leader election is a consumer of quorum, not a separate mechanism.

On this cluster at the time of writing (a point-in-time snapshot, trimmed; holders move):

```text
$ kubectl get leases -n kube-system
NAME                                     HOLDER
apiserver-56c5puqxybhyyfw7mz4qshsiia     apiserver-56c5..._088f4814-...
apiserver-pmphpwiqmw35ytp6cqbacpf7ze     apiserver-pmph..._28418568-...
apiserver-qvchltqjwx2jk3vf2dm2mlgszu     apiserver-qvch..._25a36f38-...
cilium-l2announce-kube-system-cilium-gateway-homelab-gateway   k8s-worker4
cilium-operator-resource-lock            k8s-controller2-vhjbdppd67
kube-controller-manager                  k8s-controller2_af23d7f1-...
kube-scheduler                           k8s-controller2_cd2c0c6b-...
```

The three `apiserver-*` Leases are not elections; each API server keeps its own identity lease alive so the others know it exists. `kube-controller-manager` and `kube-scheduler` are leader elections, both currently won by `k8s-controller2`. Notice that the VIP is on controller1 while the controller leaders are on controller2. They are independent elections, and there is no reason for them to coincide.

`cilium-operator-resource-lock` is the Cilium operator's election. It runs two replicas, on controller2 and controller3; one is leader and the other is a standby that does no work. The `cilium-l2announce-*` Leases are a different use of the same primitive: they pick which node answers ARP for a LoadBalancer IP. More on that below.

## Informers: how controllers see the world

A controller cannot poll the API server for every object every second. Instead it uses an **informer**, which is built on two API calls.

**List.** The informer fetches every object of a type, for example all HTTPRoutes. The response carries a `resourceVersion` for the collection: a position in etcd's history, effectively "this snapshot is as of revision N".

**Watch.** It then opens a long-lived request, `GET /apis/.../httproutes?watch=true&resourceVersion=N`. The API server streams every change after revision N as `ADDED`, `MODIFIED` and `DELETED` events. The informer applies them to an in-memory cache and calls the controller's handlers, which push keys onto a work queue.

```text
          etcd revision -->  ... 100   101   102   103 ...
 list  ----snapshot @100----|
 watch                       |--MODIFIED--ADDED--DELETED--> ...
 cache  = snapshot + every event since 100
 handler: ADDED httproute/open-webui --> queue --> reconcile
```

The design depends on one assumption: **the watch stream is either delivering events or visibly broken.** When it breaks cleanly, the client handles it:

- The API server closes watches after a timeout on purpose; the informer reopens from the last `resourceVersion` it saw, so no events are missed.
- If that version is too old because etcd has compacted its history, the API server answers `410 Gone`. The informer then relists from scratch and diffs the result against its cache.
- If the TCP connection errors out, for example because the API server it was talking to restarted, the client sees the error, reconnects through the VIP to whichever API server answers, and resumes.

A controller also usually runs a periodic **resync** that replays its cache through the handlers. That repairs a missed reaction, but it replays the cache, not the API server. An object that never reached the cache is not resynced into existence.

### How a watch goes stale

The failure mode is a watch that is neither delivering nor visibly broken. From the client's point of view, a quiet stream and a dead stream look identical until something times it out. If the connection is wedged in a state that never produces an error, or the client-side machinery that should restart it has stopped, the informer sits on its cache forever. Every object it already knew about keeps working, because the controller already reconciled those. Only new objects go unnoticed.

A control-plane upgrade is the scenario most likely to cause this: every API server restarts in turn, the VIP may move, and every long-lived connection in the cluster is cut and re-established, many of them more than once. Almost all clients recover. A controller that does not recover gives you exactly the symptom from the opening.

## The incident: a route nobody heard about

After the control-plane upgrade, the new `open-webui` HTTPRoute was applied by Argo CD and stored in etcd. `kubectl get httproute` showed it. What was missing was any controller acting on it.

**Symptom.** The new host returned 404 from the Gateway. Old hosts were fine.

**What the empty status means.** App-side problems such as a wrong Service name or port still produce a route *with* status, because a Gateway controller has processed it and recorded the outcome in its conditions. A route with an empty `status.parents` has not been looked at by any Gateway controller.

**The real cause.** The Gateway's `attachedRoutes` was 15 and the cluster held 16 HTTPRoutes. The Cilium operator, which translates Gateway API objects into Envoy configuration, held a cache missing the new route, and its leader logged no Gateway or HTTPRoute activity at all. Its watches had gone stale across the API server restarts. Existing routes kept serving because their Envoy configuration had been generated before the upgrade.

**The fix.** Delete the leader pod:

```bash
kubectl get lease -n kube-system cilium-operator-resource-lock \
  -o jsonpath='{.spec.holderIdentity}'
kubectl delete pod -n kube-system <cilium-operator leader pod>
```

The standby replica wins the lease, starts its informers with a fresh list, sees all 16 routes, and the new route was `Accepted` within seconds. This restarts only the operator; Cilium agents and the datapath on each node are untouched, so it carries none of the risk of an agent restart. It is also a GitOps-compatible fix: no config changes, just a pod the Deployment immediately replaces.

**Prevention.** After any control-plane upgrade, if a new route stays status-less, compare the Gateway's count with the cluster's before debugging the app:

```bash
kubectl get gateway -n kube-system homelab-gateway \
  -o jsonpath='{.status.listeners[*].attachedRoutes}'
kubectl get httproute -A --no-headers | wc -l
```

If the counts disagree, the operator's view is stale. I did not prove the precise mechanism of the stall from the logs; the evidence is the silent leader and the immediate recovery after a fresh list.

## A second lease story: the L2 announcement

The `cilium-l2announce-*` Leases show the opposite failure: the lease is fine and the work behind it is not.

Cilium announces LoadBalancer IPs on the LAN, such as the Gateway's `192.168.1.220`. Like the VIP, only one node may answer ARP for an address, so Cilium elects one per Service with a Lease. After a Cilium agent rollout, `k8s-worker4` still held the Gateway's lease and kept renewing it, and the Gateway still reported `Programmed=True`. But that node had stopped answering ARP. From the LAN, every connection to `.220` timed out; from inside the cluster, the same Gateway returned 200.

That split is the fingerprint: in-cluster works and LAN times out means L2 announcement, not Envoy or the backends. A healthy renewal loop proves the holder's agent can talk to the API server, not that it is doing its job. The fix is to delete the Lease and let another node win it, which [`just gateway-repair-l2`](../../justfile) does only when the IP is unreachable:

```bash
kubectl delete lease -n kube-system \
  cilium-l2announce-kube-system-cilium-gateway-homelab-gateway
```

Both incidents share a lesson: a lease or a watch is a claim about liveness made by the component itself. When that claim and the observed behaviour disagree, trust the behaviour and force a re-election or a relist.

## Hands-on

These are all read-only.

**1. Who holds what.**

```bash
kubectl get leases -n kube-system
kubectl get lease -n kube-system kube-scheduler -o yaml
```

Look at `holderIdentity`, `leaseDurationSeconds` and `renewTime`. Run the second command twice a few seconds apart and watch `renewTime` advance. A Lease whose `renewTime` stops moving has a dead holder that is about to be replaced.

**2. etcd membership and health.**

```bash
talosctl etcd members --nodes 192.168.1.211
talosctl etcd status  --nodes 192.168.1.211,192.168.1.212,192.168.1.213
```

You want three members, none with `LEARNER true`. In `status`, every node should report the same leader ID and close raft indices. A member whose index lags far behind the others is not keeping up.

**3. Where the VIP is.**

```bash
talosctl get addresses --nodes 192.168.1.211,192.168.1.212,192.168.1.213 | grep 210
```

Exactly one node should list `192.168.1.210/32`. None means no control plane currently qualifies, so check etcd on each controller next.

**4. Watch the watch.**

```bash
kubectl get httproute -A --watch -v=6
```

At verbosity 6, kubectl logs each HTTP request it makes. Look for a plain `GET` on the `httproutes` collection (the list) followed by a `GET` with `watch=true` and a `resourceVersion` parameter (the watch starting from the list's position). Change a route in another terminal and the update should appear on this stream without a new list.

**5. Compare a controller's view with the cluster.**

```bash
kubectl get gateway -A -o 'custom-columns=NAME:.metadata.name,ROUTES:.status.listeners[*].attachedRoutes'
kubectl get httproute -A --no-headers | wc -l
```

`attachedRoutes` is reported per listener, so the Gateway shows one count for HTTP and one for HTTPS. The same pattern works for any controller that writes status: compare what it reports against what exists.

## Takeaways

- The control plane needs three different HA strategies: active-active for the stateless API server, Raft quorum for etcd, and Lease-based leader election for controllers.
- etcd should have an odd number of members. Two members tolerate no failures, and four tolerate only one, the same as three.
- The Talos VIP is a floating address elected through etcd, not a load balancer. All traffic to it lands on one healthy control plane.
- Informers trust that a watch either delivers events or fails loudly. After API server restarts, a status-less new object with old objects still working points at a stale controller, and restarting the leader forces a fresh list.
- A lease being renewed proves the holder is alive, not that it is doing its job. Check the behaviour, and delete the lease or pod to force a new holder.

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
- **Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles** (this guide)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
