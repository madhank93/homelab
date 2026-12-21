# The life of one request: from a browser on the internet to a pod in my living room

Tracing one HTTPS request hop by hop through Cloudflare DNS, a VPS reverse proxy, a WireGuard tunnel and Cilium, and seeing which layer rewrites what at each step.

After a power outage, every in-cluster app on my public status page went red at once. The pods themselves were fine. Requests coming in from the internet through the VPS were simply timing out.

The cause turned out to be two components that each worked fine on their own and failed only when they landed on the same node. To see why, you have to know every hop a request takes between a browser somewhere on the internet and a pod running on a mini PC in my living room. This post is the map. Later posts in the series go deeper on each layer.

## The problem, from first principles

### A service at home has no public address

The cluster lives on `192.168.1.0/24`, a private range behind a consumer router. Nothing on the internet can route to `192.168.1.220`. The usual fixes are a port forward, which puts my home IP in public DNS, or a hosted tunnel, which puts a third party in the TLS path. I wanted neither.

So the public entry point has to be somewhere that does have a public address: a small VPS I call **Bifrost**. That creates the next problem.

### The VPS cannot reach the LAN either

The VPS has a public IP but no route into my home network, and my router will not accept unsolicited inbound connections. Something on the home side has to dial out and hold a tunnel open. That is a **WireGuard** tunnel managed by **NetBird**: the NetBird server runs on the VPS, one NetBird peer runs on the VPS host, and one runs inside the cluster. Because the in-cluster peer makes the outbound connection, the router needs no port forward.

### A tunnel delivers packets to a peer, not to a service

When a packet comes out of the tunnel inside the cluster, it lands on the peer's `wt0` interface with a destination of `192.168.1.220`. The peer is not that address. It has to forward the packet onward, like a router, and it has to make sure the reply comes back to it and not somewhere else.

### One IP has to front every app

`192.168.1.220` is not a machine. It is a LoadBalancer IP that **Cilium** hands out and announces on the LAN with ARP from one worker at a time. Behind it sits **Envoy**, configured through the Kubernetes **Gateway API**, which looks at the HTTP `Host` header and picks the right backend Service.

Each layer exists because the one below it cannot do the job alone. Here is the whole path.

## The map

```text
 Browser (somewhere on the internet)
    |
    | 1. DNS: grafana.madhan.app ?          Cloudflare (DNS-only, not proxied)
    |    -> A record = the VPS public IP
    |
    | 2. TCP :443, TLS ClientHello SNI=grafana.madhan.app
    v
+--------------------------- Bifrost VPS --------------------------------+
|  Traefik (Docker bridge 172.30.0.10)                                    |
|    - terminates TLS (Let's Encrypt cert via Cloudflare DNS-01)         |
|    - ForwardAuth to Authentik, unless the service has SkipAuth          |
|    - proxies plain HTTP to http://192.168.1.220:80                      |
|        |                                                                |
|        | 3. Docker MASQUERADE: src 172.30.0.10 -> VPS's NetBird IP      |
|        v                                                                |
|  netbird-agent "bifrost-agent" (network_mode: host)                     |
|    route 192.168.1.0/24 dev wt0  (NetBird routing table)                |
|        |                                                                |
|        | 4. WireGuard: inner packet encrypted into UDP                  |
+--------|----------------------------------------------------------------+
         |  P2P when hole punching works (STUN on UDP 3478),
         |  otherwise the relay over WebSocket on :443
         v
+--------------------------- Home LAN / cluster -------------------------+
|  k8s-worker1 (wherever the scheduler put the peer)                      |
|  +-- pod netbird-peer-0 (own network namespace) --------------------+  |
|  |  wt0  100.109.x.x/16   <- 5. decrypted: src VPS NetBird IP,     |  |
|  |   |                              dst 192.168.1.220:80            |  |
|  |   | 6. kernel IP forward wt0 -> eth0                             |  |
|  |   |    NETBIRD-RT-NAT MASQUERADE: src -> pod IP 10.244.x.x       |  |
|  |  eth0 10.244.x.x                                                 |  |
|  +---|---------------------------------------------------------------+  |
|      | veth (lxc) -- Cilium BPF sees dst 192.168.1.220:80              |
|      | 7. Gateway Service is an L7 LB: redirect to node-local Envoy     |
|      v                                                                  |
|  Envoy (Cilium Gateway API, listener http :80)                          |
|      | 8. HTTPRoute match Host: grafana.madhan.app                       |
|      |    -> Service grafana:3000 -> pick an endpoint                    |
|      v                                                                  |
|  new TCP connection to pod 10.244.y.y:3000 (any node)                   |
|                                                                         |
|  -- LAN path, for contrast -----------------------------------------    |
|  laptop -> DNS *.madhan.app = 192.168.1.220 -> ARP -> lease holder     |
|  (e.g. k8s-worker4) ens18 -> Cilium BPF -> Envoy :443 (wildcard TLS)   |
+-------------------------------------------------------------------------+
```

## Hop by hop

The hostname in the examples is `grafana.madhan.app`, the one service currently in the public list.

| # | Hop | Component | Src -> Dst after this hop | What to inspect |
|---|---|---|---|---|
| 1 | Name lookup | Cloudflare DNS | browser -> resolver | `dig +short grafana.madhan.app` returns the VPS |
| 2 | TLS to the edge | Traefik on the VPS | browser:ephemeral -> VPS:443 | `curl -v` shows a Let's Encrypt cert for the hostname |
| 3 | Proxy upstream | Traefik + Docker NAT | VPS NetBird IP -> 192.168.1.220:80 (plain HTTP) | `public-services.yml`, `services.yml` |
| 4 | Into the tunnel | bifrost-agent `wt0` | outer: VPS -> home router (UDP), inner unchanged | `netbird routes list`, `ip route show table 7120` |
| 5 | Out of the tunnel | k8s-routing-peer `wt0` | VPS NetBird IP -> 192.168.1.220:80 | `netbird status -d` (P2P or relayed) |
| 6 | Forward + NAT | pod kernel, `NETBIRD-RT-NAT` | pod IP -> 192.168.1.220:80 | `iptables -t nat -L -n -v` counters |
| 7 | Service lookup | Cilium BPF at the pod's veth | pod IP -> node-local Envoy | `cilium-dbg service list` for `192.168.1.220` |
| 8 | L7 routing | Envoy, Gateway API | Envoy -> backend pod IP:3000 | `kubectl get httproute -A` |

Now each hop in detail.

### 1. DNS decides which path you take

Every record in the zone is created by Pulumi in [`core/cloud/cloudflare.go`](../../core/cloud/cloudflare.go), and every one is DNS-only (`Proxied: false`). Cloudflare answers the query and then drops out of the data path. It never sees the request.

The default is private. A wildcard `*.madhan.app` points at the Gateway's LAN IP, so any hostname without its own record resolves to `192.168.1.220`, an address that only works if you are on the LAN or the VPN. A service becomes public only when it is listed in `publicServices`:

```go
var publicServices = []PublicService{
	// Grafana runs its own Authentik OIDC login, so forwardauth would only add a second prompt.
	{Name: "grafana", SkipAuth: true},
}
```

Each entry gets an A record pointing at the VPS, which overrides the wildcard for that one name. That single list is the whole exposure policy.

### 2. Traefik terminates TLS on the VPS

The browser opens TCP to the VPS on port 443. Traefik answers with a certificate it got from Let's Encrypt through a Cloudflare DNS-01 challenge (the `cloudflare-dns` resolver defined in [`traefik.yml`](../../core/cloud/bifrost/traefik/traefik.yml) and referenced by each router). This is where the browser's TLS session ends.

The router for each public service is generated from that same `publicServices` list by `generateTraefikPublicServices` in [`hetzner.go`](../../core/cloud/hetzner.go):

```yaml
http:
  routers:
    grafana:
      rule: "Host(`grafana.madhan.app`)"
      service: k8s-gateway
      tls:
        certResolver: cloudflare-dns
```

A service without `SkipAuth` also gets `middlewares: [authentik-forwardauth]`. Before proxying, Traefik sends a sub-request to Authentik, which runs on the same VPS. No session means a redirect to the login page, and the request never leaves the VPS. Grafana skips this because it does its own OIDC login against the same Authentik.

### 3. Traefik proxies plain HTTP to the LAN IP

The backend for every public cluster service is the same, from [`services.yml`](../../core/cloud/bifrost/traefik/dynamic/services.yml):

```yaml
    k8s-gateway:
      loadBalancer:
        servers:
          - url: "http://192.168.1.220"
```

Two rewrites happen here. TLS is gone, so the request is plain HTTP to port 80, carrying the original `Host` header. And because Traefik runs on a Docker bridge network (`172.30.0.10`), Docker's MASQUERADE rule rewrites the source to the address of the interface the packet leaves through. That interface is `wt0`, so the source becomes the VPS's NetBird overlay IP.

Plain HTTP across the internet sounds bad, but the next hop wraps it in WireGuard, so it is encrypted on the wire anyway.

### 4. bifrost-agent puts it into the tunnel

The NetBird server container on the VPS coordinates the mesh but creates no WireGuard interface of its own. The interface comes from a second container, `netbird-agent`, in [`docker-compose.yml`](../../core/cloud/bifrost/docker-compose.yml):

```yaml
  netbird-agent:
    image: netbirdio/netbird
    network_mode: host
    cap_add: [NET_ADMIN, SYS_MODULE]
    environment:
      - NB_HOSTNAME=bifrost-agent
```

`network_mode: host` matters: `wt0` and its routes have to live in the VPS host's network namespace, where the packet from the Docker bridge gets routed. NetBird installs `192.168.1.0/24 dev wt0` in its own routing table (`7120`) because the in-cluster peer advertises that subnet. Without this container, Traefik has no route to `192.168.1.220` and every public cluster route returns 504.

WireGuard encrypts the whole IP packet and sends it as UDP. The inner addresses are not touched. When hole punching works the two peers talk directly (P2P), using STUN on UDP 3478 to discover their public addresses. When it fails they fall back to the NetBird relay, which runs over WebSocket on 443 on the VPS. On the day I wrote this, `netbird status -d` on the cluster peer showed `Connection type: P2P`.

### 5. k8s-routing-peer takes it out of the tunnel

On the home side the peer is a single-replica StatefulSet, [`workloads/networking/netbird_peer.go`](../../workloads/networking/netbird_peer.go), registered as `k8s-routing-peer`. It has no `nodeSelector`, so it runs on whichever worker the scheduler picks, and it does **not** use `hostNetwork`. Its `wt0` lives in the pod's own network namespace, next to the pod's `eth0`:

```text
wt0              UNKNOWN        100.109.x.x/16
eth0@if131       UP             10.244.8.252/32
```

The decrypted packet appears on `wt0` exactly as Traefik's host sent it: source is the VPS's NetBird IP, destination is `192.168.1.220:80`.

### 6. Forward and MASQUERADE inside the pod

The pod kernel sees a packet for an address that is not its own and forwards it out of `eth0`, the only other interface. On the way out it rewrites the source address to the pod IP. Two rules can do that:

```text
Chain POSTROUTING
    0     0 MASQUERADE  all  --  *  !wt0  0.0.0.0/0  192.168.1.0/24
Chain NETBIRD-RT-NAT
  206 13564 MASQUERADE  all  --  *  !lo   0.0.0.0/0  0.0.0.0/0  mark match 0x1bd21
```

The second chain belongs to NetBird itself, enabled by the Masquerade toggle on the route in the NetBird UI, and it is the one with packet counts. The first is added by the pod's `setup-iptables` init container as a fallback and matches nothing while the toggle is on.

The NAT is what makes the path work without touching the nodes. With the source rewritten to the pod IP, the backend replies to an ordinary pod address that Cilium already knows how to reach. No node needs a route back to `100.109.0.0/16`, and conntrack in the pod reverses the NAT and pushes the reply back into `wt0`. That is why the peer can float between workers.

### 7. Cilium turns the LB IP into Envoy

The packet leaves the pod through its veth pair, and Cilium's BPF program on that veth looks at the destination. `192.168.1.220:80` is the external IP of the `cilium-gateway-homelab-gateway` Service:

```text
NAME                             TYPE           EXTERNAL-IP     PORT(S)
cilium-gateway-homelab-gateway   LoadBalancer   192.168.1.220   80:32601/TCP,443:30425/TCP
```

That Service is unusual. Its only endpoint is a placeholder, `192.192.192.192:9999`. Cilium marks a Gateway Service as an L7 load balancer, so instead of DNAT'ing to the placeholder, BPF steers the connection into the Envoy proxy running on the **same node**. The packet never goes onto the LAN wire, and nobody has to ARP for `192.168.1.220`. That detail is the fix for the incident below.

### 8. Envoy routes by Host, then to the pod

The Gateway is defined in [`core/platform/cilium.go`](../../core/platform/cilium.go) with two listeners: HTTP on 80 and HTTPS on 443, the latter terminating with the wildcard certificate `wildcard-madhan-app-tls`. The public path arrives on the HTTP listener because Traefik already did TLS. HTTPRoutes are created by `kit.Route` in [`workloads/kit/kit.go`](../../workloads/kit/kit.go) without a `sectionName`, so they attach to both listeners and there is no HTTP-to-HTTPS redirect for Traefik to loop on.

Envoy matches `Host: grafana.madhan.app`, picks an endpoint of the `grafana` Service on port 3000, and opens a **new** TCP connection to that pod. That pod can be on any node. From here it is ordinary pod-to-pod traffic. The response goes back through Envoy, back through the pod's conntrack into `wt0`, through the tunnel, to Traefik, which encrypts it with its own certificate for the browser.

## The LAN path, for contrast

On the LAN the same hostname takes a much shorter route:

1. The wildcard resolves `grafana.madhan.app` to `192.168.1.220`. (Strictly, Grafana has its own record pointing at the VPS, so LAN clients hairpin out to the VPS and back unless local DNS overrides it. Any LAN-only name takes the short path.)
2. The laptop ARPs for `192.168.1.220`. Cilium's L2 announcements make exactly one worker answer, the one holding the Kubernetes Lease `cilium-l2announce-kube-system-cilium-gateway-homelab-gateway`. Control-plane nodes are excluded by the `CiliumL2AnnouncementPolicy`.
3. The frame arrives on that worker's `ens18`, where Cilium's BPF runs, and is steered to that node's Envoy.
4. Envoy terminates TLS on port 443 with the wildcard certificate and routes as before.

No VPS, no ForwardAuth, no tunnel, no NAT except Cilium's own service translation. Both paths end at the same Gateway, which is the point: one routing table for every app, two ways to reach it.

## Why wt0 is not a Cilium device

Cilium attaches its BPF programs to the interfaces listed in `devices`. In [`cilium.go`](../../core/platform/cilium.go) that list is `ens18` and `eth0` (the same VirtIO NIC under predictable and classic naming), and the doc comment says never to add `wt0`.

A WireGuard interface is `NOARP,POINTOPOINT`: packets on it are bare IP, with no Ethernet header. As the comment in `cilium.go` records, Cilium's TC BPF on such a device silently drops the frames, without a single event in `cilium monitor`. The public path would die with no trace.

The design avoids this entirely. `wt0` stays in a pod namespace that Cilium does not manage as a device, and traffic reaches Cilium through the pod's veth, which is plain Ethernet. Cilium sees the forwarded packet the same way it sees any packet a pod sends.

## The incident, explained

**Symptom.** After the outage, Gatus on the VPS showed every in-cluster service red while the pods were fine.

**Real cause.** At the time, the peer ran with `hostNetwork`, so its `wt0` lived in the node's own namespace. A forwarded packet for `192.168.1.220` was routed by the node kernel out of `ens18`, which meant the node had to ARP for `.220` like any LAN client. After the reboot the scheduler put the peer on the same worker that won the Gateway's L2 lease. That node was now asking the LAN "who has `192.168.1.220`?" about an address it was announcing itself. Cilium answers ARP requests that arrive from other hosts, but the node's kernel does not own the address, so its own request got no reply. In `/proc/net/arp` the entry for `192.168.1.220` had flags `0x0` and hardware address `00:00:00:00:00:00`: an incomplete entry.

Every request from the VPS sat waiting on ARP until Traefik timed out.

**Quick fix.** Delete the lease so another worker wins it. That works until the next reboot puts them together again.

**Real fix.** Move the peer out of `hostNetwork` into its own pod namespace. Now the packet leaves through the pod's veth, Cilium does the service lookup at hop 7, and no ARP for `.220` happens at all. It was verified with the peer and the lease both on worker4: all Gatus checks green.

**Prevention.** The constraint is written where the next person will see it: the doc comment on `NewNetbirdPeerChart` says it must not use `hostNetwork` and explains why. Today the lease is on `k8s-worker4` and the peer on `k8s-worker1`, and that no longer matters.

## Hands-on

These are read-only and work on any cluster with a similar setup. Replace names as needed.

```bash
# 1. Which path does a name take? A public IP means the VPS, a 192.168 address means LAN-only.
dig +short grafana.madhan.app
dig +short something-private.madhan.app
```

```bash
# 2. Where is the Gateway IP announced, and where is the routing peer?
kubectl -n kube-system get lease \
  cilium-l2announce-kube-system-cilium-gateway-homelab-gateway \
  -o jsonpath='{.spec.holderIdentity}{"\n"}'
kubectl -n netbird get pod netbird-peer-0 -o wide
```

With `hostNetwork`, the same node in both outputs is the failure condition. In a pod namespace it is harmless.

```bash
# 3. Is the tunnel up, and direct or relayed?
kubectl -n netbird exec netbird-peer-0 -c netbird -- netbird status -d \
  | grep -E 'Status|Connection type|Networks'
```

Look for `Connected`, `Connection type: P2P` (or `Relayed`), and `Networks: 192.168.1.0/24`.

```bash
# 4. Is the NAT actually matching? Counters should grow while you load a page.
kubectl -n netbird exec netbird-peer-0 -c netbird -- iptables -t nat -L -n -v \
  | grep -E 'Chain|MASQUERADE'
```

```bash
# 5. What does Cilium think 192.168.1.220 is, and which devices does it own?
NODE=$(kubectl -n netbird get pod netbird-peer-0 -o jsonpath='{.spec.nodeName}')
CILIUM=$(kubectl -n kube-system get pods -l app.kubernetes.io/name=cilium-agent \
  --field-selector spec.nodeName=$NODE -o name)
kubectl -n kube-system exec $CILIUM -c cilium-agent -- cilium-dbg status | grep KubeProxyReplacement
kubectl -n kube-system exec $CILIUM -c cilium-agent -- cilium-dbg service list | grep 192.168.1.220
```

The `KubeProxyReplacement` line lists the devices Cilium attached to (`ens18` here); it must not list `wt0`. The service entries for `.220` should exist for ports 80 and 443.

```bash
# 6. Which HTTPRoute claims the hostname?
kubectl get httproute -A -o custom-columns=NS:.metadata.namespace,NAME:.metadata.name,HOSTS:.spec.hostnames
```

## Takeaways

- Two rewrites define the public path: Traefik ends TLS and turns HTTPS into HTTP to `192.168.1.220:80`, and the routing peer replaces the overlay source IP with its pod IP so replies find their way back without any node routes.
- DNS is the switch between paths. A wildcard to a private IP makes everything LAN-only by default, and one list in code decides what gets a public record and a Traefik router.
- Where an interface lives matters as much as what it does. `wt0` in the host namespace needed ARP for an IP the host announced itself; `wt0` in a pod namespace hands packets to Cilium through a veth and never ARPs at all.
- Keep non-Ethernet interfaces away from Cilium's device list. The failure mode is silent drops with no monitor events, which is the hardest kind to debug.
- Both paths end at one Gateway. When something breaks, ask which hop's rewrite failed, and inspect that hop with the command from the table.

---

**More in this series:** see [the index](README.md).

- **The life of one request: from a browser on the internet to a pod in my living room** (this guide)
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
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
