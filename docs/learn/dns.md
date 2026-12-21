# Who answers port 53? DNS in a home network and a cluster from first principles

Recursive and authoritative DNS, stub resolvers, a public zone that hands out private answers, a mesh router that hijacks port 53, and the resolver chain inside a Talos Kubernetes cluster.

I deployed AdGuard Home in the cluster as LAN DNS: two pods behind a fixed LoadBalancer IP, `192.168.1.226`, with ad and tracker blocklists. Queried from a cluster node, it worked. Then I pointed my laptop's DNS at `192.168.1.226` by hand, and the laptop's queries never reached AdGuard.

The server was fine. My mental model was wrong. I had assumed that a DNS packet goes where its destination address says it goes. In this house it does not: the eero mesh router intercepts all port-53 traffic and answers it itself. Explaining why needs DNS rebuilt from the bottom, so this post does that. It then follows a single lookup through the home network and through the cluster.

## First principles

### Step 1: a name is a question, not an address

Programs connect to IP addresses. People type names. DNS is the distributed database that maps one to the other, and the important word is *distributed*. No single machine knows every name. The namespace is a tree (`.` then `app.` then `madhan.app.`), and each subtree is delegated to whoever owns it.

That gives two very different kinds of DNS server.

- **Authoritative servers** hold the actual records for a zone. Cloudflare's nameservers are authoritative for `madhan.app`. They answer only for their zone and never go looking for anything else.
- **Recursive resolvers** know no records of their own. They take a question, walk the tree from the root down, cache what they learn, and hand back a final answer. Quad9 (`9.9.9.9`), Cloudflare's `1.1.1.1`, your ISP's resolver and AdGuard Home are all recursive resolvers. AdGuard does not walk the tree itself: it forwards to upstream resolvers and adds filtering in front of them.

Why do recursive resolvers need to exist? Because walking the tree costs several round trips per name, and thousands of clients asking the same questions would hammer the root and TLD servers. A resolver turns that walk into one round trip and a cache hit for everyone behind it.

### Step 2: the stub resolver on every machine

Your laptop does not walk the tree either. It runs a **stub resolver**: a small piece of the OS (glibc, musl, macOS `mDNSResponder`) that knows only "send the question to the configured resolver and wait". On Linux that configuration is `/etc/resolv.conf`:

```text
nameserver 10.96.0.10
search adguard.svc.cluster.local svc.cluster.local cluster.local
options ndots:5
```

Three lines, three ideas. `nameserver` is the recursive resolver to ask. `search` is a list of suffixes to try on short names. `ndots` decides when to try those suffixes. Keep this file in mind, because it comes back inside the cluster.

### Step 3: who tells the stub which resolver to use?

Nobody types a resolver address into every phone and TV. **DHCP** hands it out along with the IP address and default gateway. So the resolver a device uses is whatever the DHCP server on its network decides, unless someone overrides it by hand.

This is the first lever on a home network, and on mine it is stuck. The AT&T BGW320 gateway cannot change the DNS servers its DHCP hands out. So the AdGuard docs in the repo tell you to set DNS by hand on each device, with Quad9 as the second server.

### Step 4: port 53 is just a port

A DNS query is a small UDP datagram (TCP for large answers) to port 53. Nothing in the protocol stops a router in the path from noticing "UDP to port 53", rewriting the destination, and answering the query itself. Plain DNS is unencrypted and unauthenticated, so the client cannot tell. Some routers do this deliberately, to enforce their own filtering or to make sure their local names resolve. The eero does, and that explains the hook: the laptop addressed `192.168.1.226`, the eero answered, and AdGuard never saw the packet.

The protocols that resist this are DNS-over-HTTPS and DNS-over-TLS, which travel on 443 and 853 inside encryption. AdGuard uses DoH for its own upstreams, so its outbound queries cannot be rewritten in transit. The hop from the laptop to AdGuard is still plain port 53.

### Step 5: one zone, answers that only work in one place

Classic **split-horizon DNS** means the same name gets different answers depending on who asks: an internal view and an external view, served by different servers or by one server that checks the client address.

This homelab does something simpler that gets most of the benefit. There is only one view, the public Cloudflare zone, but most of its answers are **private addresses**. `*.madhan.app` points at `192.168.1.220`, the Cilium Gateway on the LAN. Anyone on the internet can resolve `harbor.madhan.app`, and they get an RFC 1918 address that routes nowhere for them. On the LAN, or over the NetBird VPN that routes `192.168.1.0/24`, the same answer works. The split happens at the routing layer, not in DNS.

A few names have their own records pointing at the VPS instead. DNS wildcards only match names that have no record of their own, so an explicit record beats `*` without any special ordering.

## How this homelab wires it

### The topology

```text
                         Internet
                            |
                 +----------+-----------+
                 |  AT&T BGW320         |  192.168.1.254
                 |  DHCP DNS: fixed     |
                 +----------+-----------+
          192.168.1.0/24    |
     +----------------------+------------------------------+
     |                      |                              |
 +---+-------------+   +----+-----------------------+   +--+------------+
 | eero (router    |   | Talos nodes .211-.213,     |   | Proxmox host  |
 | mode)           |   | .221-.224                  |   | 192.168.1.235 |
 | LAN             |   | LB IPs: .220 Gateway       |   +---------------+
 | 192.168.4.0/22  |   |         .226 AdGuard DNS   |
 | intercepts :53  |   +----------------------------+
 +---+-------------+
     |
 laptop, phones, TV
```

Wi-Fi clients sit behind the eero on its own `192.168.4.0/22` network and reach the cluster through it. Every DNS packet they send passes the eero first, and the eero answers it.

### Cloudflare: the authoritative side

The zone is managed by Pulumi in [`core/cloud/cloudflare.go`](../../core/cloud/cloudflare.go). Every record is an `A` record with `Proxied: false`, so Cloudflare serves the address directly and does not put its own proxy in front:

```go
if err := newRecord("*", "wildcard-madhan-app", config.C.Cluster.GatewayIP,
    "Homelab wildcard - LAN gateway"); err != nil {
    return err
}
```

Making a service public is a single list entry. Each entry gets an explicit record pointing at the VPS, which beats the wildcard:

```go
// To make a service LAN-only: remove it from this list — DNS falls back to the wildcard.
var publicServices = []PublicService{
    {Name: "grafana", SkipAuth: true},
}
```

The always-public Bifrost names (`auth`, `netbird`, `proxy`, `*.proxy`, `uptime`) also point at the VPS. DNS-only matters here. With Cloudflare's proxy on, the published address would be a Cloudflare edge IP, and a private `192.168.1.220` cannot sit behind a public proxy at all.

### The nodes: two resolvers and a local cache

Talos nodes have static addressing. [`core/platform/talos.go`](../../core/platform/talos.go) writes the nameservers from [`config/config.yml`](../../config/config.yml) into every machine config:

```yaml
nameservers: [1.1.1.1, 192.168.1.254]
```

So a node's upstreams are one public resolver and the AT&T gateway. On a live node:

```text
$ talosctl -n 192.168.1.221 get resolvers
NODE            NAMESPACE   TYPE             ID          VERSION   RESOLVERS                     SEARCH DOMAINS
192.168.1.221   network     ResolverStatus   resolvers   2         ["1.1.1.1","192.168.1.254"]   []
```

Talos also runs a small caching DNS proxy on the host, called host DNS. It listens on two addresses:

```text
$ talosctl -n 192.168.1.221 get hostdnsconfig -o yaml
spec:
    enabled: true
    listenAddresses:
        - 127.0.0.53:53
        - 169.254.116.108:53
```

The second address is for CoreDNS. Talos's `forwardKubeDNSToHost` setting, on by default for clusters created on recent Talos releases and enabled here, points CoreDNS's upstream at `169.254.116.108` rather than at the node's raw resolver list. Cilium has to cooperate with this. The comment in [`core/platform/cilium.go`](../../core/platform/cilium.go) records why `bpf.hostLegacyRouting` is on:

```go
// Talos enables forwardKubeDNSToHost by default; Cilium's eBPF host-routing
// conflicts with this — host-namespace DNS queries get misrouted.
```

There is no NodeLocal DNSCache DaemonSet. Talos host DNS fills the same role: a per-node cache between CoreDNS and the outside world.

### Inside the cluster: CoreDNS, search lists and ndots

Every pod with the default `dnsPolicy: ClusterFirst` gets a `resolv.conf` written by the kubelet. Here is the real one from an AdGuard pod:

```text
search adguard.svc.cluster.local svc.cluster.local cluster.local
nameserver 10.96.0.10
options ndots:5
```

`10.96.0.10` is the `kube-dns` Service, backed by two CoreDNS pods. CoreDNS answers `cluster.local` from the Kubernetes API and forwards everything else:

```text
kubernetes cluster.local in-addr.arpa ip6.arpa {
    pods insecure
    fallthrough in-addr.arpa ip6.arpa
    ttl 30
}
forward . /etc/resolv.conf {
   max_concurrent 1000
}
```

`forward . /etc/resolv.conf` reads the CoreDNS pod's own `resolv.conf`. CoreDNS runs with `dnsPolicy: Default`, so it inherits the node's resolver, which on Talos is host DNS. The full chain for an external name from a pod:

```text
pod stub ──> 10.96.0.10 (CoreDNS) ──> 169.254.116.108 (Talos host DNS)
         ──> 1.1.1.1 / 192.168.1.254 ──> root, .app, Cloudflare NS
```

Now `ndots:5`. The rule: if a name has fewer than five dots, the stub tries every search suffix *before* trying the name as written. `harbor.madhan.app` has two dots, so a pod looking it up sends these queries in order (expected results, not captured output):

```text
harbor.madhan.app.adguard.svc.cluster.local   -> NXDOMAIN
harbor.madhan.app.svc.cluster.local           -> NXDOMAIN
harbor.madhan.app.cluster.local               -> NXDOMAIN
harbor.madhan.app                             -> 192.168.1.220
```

That is four round trips instead of one, doubled if the client asks for both A and AAAA. The default exists so that `harbor` and `harbor.harbor` resolve to in-cluster Services without the caller knowing the cluster domain. The cost lands on every external name. CoreDNS answers the misses quickly because they are inside `cluster.local`, so it is usually harmless. Under heavy load it multiplies query volume, and a dropped UDP packet in any of the four lookups shows up as a slow request. A trailing dot (`harbor.madhan.app.`) marks a name as fully qualified and skips the search list.

### AdGuard: a resolver as a LoadBalancer

[`workloads/networking/adguard.go`](../../workloads/networking/adguard.go) runs a two-pod StatefulSet with required anti-affinity, so a node reboot does not take DNS down. It exposes UDP and TCP 53 on a `LoadBalancer` Service whose IP Cilium announces over L2 ARP. The resolver config is in git, in [`adguard_config.yml`](../../workloads/networking/adguard_config.yml):

```yaml
dns:
  upstream_dns:
    - https://dns.quad9.net/dns-query
    - https://cloudflare-dns.com/dns-query
  bootstrap_dns: [9.9.9.9, 1.1.1.1]
  upstream_mode: load_balance
  # The LoadBalancer SNATs clients to node IPs, so a per-client limit would
  # throttle the whole house.
  ratelimit: 0
```

Two details follow from the earlier steps. `bootstrap_dns` exists because a DoH upstream is itself a hostname: AdGuard needs plain DNS once to find `dns.quad9.net` before it can use it. The `ratelimit: 0` comment follows from the LoadBalancer path. With `externalTrafficPolicy: Cluster`, the node holding the L2 lease SNATs clients it forwards to a pod on another node, so AdGuard mostly sees node IPs, not devices.

## The incident, explained by the mechanism

**Symptom.** AdGuard answered correctly when queried from a node. With the laptop's DNS set to `192.168.1.226` by hand, the laptop's queries never reached it.

**Real cause.** Step 4. The laptop sits behind the eero, and the eero intercepts every port-53 packet regardless of destination. Per-device DNS settings decide only where the packet is *addressed*. The eero decides who *answers*.

**Fix.** Use the interception instead of fighting it. The eero has a Customized DNS setting that applies to every client behind it. The plan is primary `192.168.1.226`, secondary `9.9.9.9`, and eero's own filtering off. Then verify from the laptop that `dig doubleclick.net` returns `0.0.0.0`. **This is still a TODO.** I have not made the change yet, and the client-setup section of the AdGuard docs still describes per-device settings, which do not work behind this eero. Once it is done, AdGuard will see a single client, the eero, which is one more reason the per-client rate limit stays off.

**Prevention.** Before adding a resolver, find out who answers port 53 on the path. `dig @server` against a name only that server can answer is a quick test. The next section shows how.

### Open lab: worker1's flaky host DNS

The v0.1.8 release notes list "k8s-worker1 host DNS is flaky" as open after rollout. By 2026-11-02 it was marked resolved, with no timeouts since the node's last boot, but no root cause is recorded. That makes it a useful exercise. With the chain above, the candidates fall into layers:

- **Upstreams.** The node has two resolvers of very different kinds: a public anycast resolver and the AT&T gateway. If one of them drops or rate-limits queries, failures look random.
- **Host DNS.** The Talos cache at `169.254.116.108` sits between CoreDNS and those upstreams, and depends on Cilium's legacy host routing to receive traffic.
- **CoreDNS placement.** Both CoreDNS pods run on control-plane nodes, so a pod on worker1 always crosses the network to reach them. A broken Cilium datapath on either end looks like a DNS problem.
- **Amplification.** `ndots:5` turns one lookup into four, which turns a small packet-loss rate into a visible failure rate.

If it comes back, the commands below separate those layers quickly.

## Hands-on

All of these are read-only.

**1. Walk the tree yourself.**

```bash
dig +trace harbor.madhan.app
```

Look for the delegation chain: root servers, then the `.app` servers, then Cloudflare's nameservers returning `192.168.1.220`. Answers from your own resolver never appear here. `+trace` asks each authoritative server directly. If you are behind an intercepting router, even this can be answered locally, which is a tell in itself.

**2. Ask specific servers and compare.**

```bash
dig +short doubleclick.net @192.168.1.226   # AdGuard: expect 0.0.0.0
dig +short doubleclick.net @9.9.9.9         # Quad9: a real address
dig +short doubleclick.net @1.1.1.1
```

If all three return the same real address, something on your path is answering for them. Run the same commands from a node or a wired host on the main LAN, where the eero is not in the path, and compare. A difference between the two locations is the interception.

**3. Check what the authoritative server says for a public name.**

```bash
dig +short grafana.madhan.app @$(dig +short NS madhan.app | head -1)
dig +short nothere.madhan.app @1.1.1.1
```

The first should be the VPS address, from its explicit record. The second should be `192.168.1.220`, from the wildcard.

**4. Look at a pod's resolver config and watch ndots in action.**

```bash
kubectl run dnsdebug --rm -it --restart=Never --image=busybox -- sh
cat /etc/resolv.conf
nslookup -debug harbor.madhan.app
nslookup harbor.madhan.app.
```

The first lookup should show the search-suffix attempts before the real one. The trailing-dot version goes straight out. `--rm` deletes the pod on exit.

**5. Inspect the cluster and node layers.**

```bash
kubectl get pods -n kube-system -l k8s-app=kube-dns -o wide
kubectl get cm -n kube-system coredns -o jsonpath='{.data.Corefile}'
talosctl -n <node-ip> get resolvers
talosctl -n <node-ip> get hostdnsconfig -o yaml
```

Note which nodes run CoreDNS, and where `forward` points. On Talos, confirm that host DNS is enabled and listening on `169.254.116.108`.

## Takeaways

- Recursive resolvers answer questions. Authoritative servers own the answers. Every "DNS is broken" report is really "which hop in the chain is broken", and `dig @server` tests one hop at a time.
- The resolver a device uses comes from DHCP or a manual override, but plain port 53 can be intercepted by any router on the path. Find out who actually answers before you deploy a new resolver.
- A public zone with private answers gets most of the benefit of split-horizon DNS without running two views. Reachability decides who can use an answer, and explicit records override the wildcard.
- In Kubernetes, a lookup passes through the pod stub, CoreDNS, and (on Talos) the node's host DNS before it leaves the node. `ndots:5` multiplies external lookups along that path. A trailing dot or a lower `ndots` is the fix when that matters.
- Write down what you have not fixed. The eero change is still open and worker1's DNS went quiet without a known cause, and saying so is more useful than a post that pretends otherwise.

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
- **Who answers port 53? DNS in a home network and a cluster from first principles** (this guide)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
