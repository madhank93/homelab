# A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles

How one `just core hetzner up` turns an empty Hetzner account into a hardened VPS running Traefik, NetBird and Authentik, how secrets get there without touching git, and how a handful of Cloudflare records decide which names are public.

For a while every public URL in my homelab returned **504**. Traefik on the VPS was up, its certificates were valid, Authentik answered. The cluster was healthy too. The container that carries traffic from the VPS into the home network, `netbird-agent`, was defined in `docker-compose.yml` and had simply never been started: nothing in the provisioning ran it. The fix was one step in a bootstrap script, but the lesson was bigger. A box that is "configured by code" is only as complete as the code that *starts* things on it, and you only find out what that code forgot when you rebuild from nothing.

This guide is about that code: how the VPS is created, what runs on it, how it is kept in step with the repo, and how DNS decides who even reaches it. What happens to a request *after* it arrives is in [the packet journey](packet-journey.md) and [Cilium and NetBird](cilium-and-netbird.md); this guide does not repeat it.

## First principles

### 1. A home network has no front door

Residential connections hand out an address you do not control, often behind carrier NAT, and opening ports on it publishes your home IP. The usual answer is a small rented server with a stable public IP that accepts traffic and forwards it home through a tunnel the *home side* opens. Nothing at home listens on the internet; the tunnel is an outbound connection that the VPS can send traffic back down.

That VPS is a single point of entry, so two properties matter more than its size:

- **Reproducible.** If it dies, a new one must come back identical, from the repo.
- **Holds no unique state you cannot regenerate**, or that state must be treated as precious.

### 2. Three layers of "configured"

Getting a cloud VM into a useful state happens in three layers, each with a different lifetime:

```text
  cloud API        ->  the machine exists: size, region, image, firewall, SSH key
  first boot       ->  packages installed once (cloud-init user data)
  every deploy     ->  config files copied, services (re)started, health-checked
```

Cloud-init runs **once**, on first boot. Changing it later does nothing to a running server, and most providers treat a change to user data as "build a new server". So anything that changes over time belongs in the third layer, which must be safe to run again and again: **idempotent**.

### 3. Imperative steps inside a declarative tool

Pulumi is declarative: it diffs desired resources against state and creates, updates or deletes. "Copy these files and run this script" is not a resource with a natural diff. The `command` provider bridges the gap: a `remote.Command` is a resource whose *create* and *update* run a shell command over SSH, and whose **triggers** are arbitrary values. When a trigger value changes, Pulumi sees a diff and runs the command again.

So the trick is to choose a trigger that changes exactly when the box needs reconfiguring. A content hash of the config directory does that.

### 4. Secrets have to land somewhere

The VPS needs real credentials: a Cloudflare token for ACME, database passwords, NetBird keys. They cannot be in git. They also should not be visible to every container. The minimum sound arrangement:

- secrets decrypted only on the laptop, into the environment of one process,
- written to files with mode `0600`, one file per consumer,
- copied over SSH, never committed,
- and any record Pulumi keeps of them is a hash, not a value.

### 5. DNS decides public vs private before any packet moves

A browser's first decision is a DNS lookup. If `grafana.example.com` resolves to a LAN address, the request never leaves the house; if it resolves to the VPS, it goes the long way round. Publishing a *private* address in *public* DNS is legal and useful: outside the LAN it is unreachable, inside it is the shortest path.

Two DNS rules make one zone do this with very few records:

- **A wildcard only answers for names that do not exist.** `*.example.com` covers `anything.example.com`, but as soon as `grafana.example.com` has its own record, that record wins. An explicit record is an override.
- **A wildcard does not reach below an existing name.** For `a.proxy.example.com`, the closest name that exists is `proxy.example.com`, so the resolver looks for `*.proxy.example.com`, not `*.example.com`. If you want a family of names under an existing one, it needs its own wildcard.

### 6. Proxied vs DNS-only

Cloudflare can either just answer DNS (the client connects to your IP) or **proxy** (the client connects to Cloudflare, which terminates TLS and connects onward). Proxying only works for HTTP(S) to an origin Cloudflare can reach. It cannot proxy to a private `192.168.x.x` address, it terminates TLS itself (which breaks SNI-based TLS passthrough), and it adds a hop in front of long-lived gRPC streams. A setup with a LAN wildcard, a TLS-passthrough router and gRPC control traffic wants plain DNS.

## How this homelab wires it

Two Pulumi stacks, both in [core/cloud/](../../core/cloud/) and routed by name in [core/main.go](../../core/main.go):

| Stack | Function | Creates |
|---|---|---|
| `hetzner` | `DeployHetznerVPS` in [hetzner.go](../../core/cloud/hetzner.go) | firewall, server, config copy, bootstrap run |
| `cloudflare` | `ManageCloudflare` in [cloudflare.go](../../core/cloud/cloudflare.go) | A records for the domain |

Both run from the laptop through `just core <stack> <action>`, which wraps `pulumi` in `sops exec-env ../secrets/bootstrap.sops.yaml` ([justfile](../../justfile)). That is the only place secrets are decrypted, and they exist only in that process's environment. Non-secret settings (server name, type, location, image, SSH key name, the VPS IP, the zone ID) come from the `hetzner:` and `cloudflare:` blocks in [config/config.yml](../../config/config.yml).

### The hetzner stack, top to bottom

```text
HCLOUD_TOKEN (env) --> hcloud provider
                         |
                         +--> Firewall "bifrost-fw"   in: 22/tcp 80/tcp 443/tcp 3478/udp
                         |
                         +--> Server "hetzner-vps"     Protect, IgnoreChanges[userData, image]
                                 |   user data = cloud-init/cloud-init-hetzner.yml
                                 v
   laptop: generate traefik/dynamic/public-services.yml
           write env/<consumer>.env from SOPS env      (0600, gitignored)
           triggerHash = sha256(every file under cloud/bifrost)
                                 |
                                 v
           CopyToRemote "configs-dir"   ./cloud/bifrost  ->  /etc/bifrost
                                 |
                                 v  DependsOn
           Command "bifrost-bootstrap"  bash /etc/bifrost/bootstrap.sh
                                         Triggers: [triggerHash]
```

**Firewall.** Four inbound rules, open to the world: SSH for Pulumi, 80 and 443 for Traefik, and 3478/udp for NetBird's STUN, which goes straight to the NetBird container because UDP bypasses Traefik. There is no inbound WireGuard port. The tunnel to home is normally direct (P2P): both peers learn their public address over STUN and punch a UDP path by sending to each other first, and the Hetzner firewall, being stateful, lets the replies back in. When hole punching fails, NetBird falls back to its relay over 443 under `/relay`.

**Server.** Ubuntu, with IPv4 and IPv6, the operator's SSH key (by Hetzner key name) and cloud-init user data. Two options do most of the safety work:

```go
// Both inputs force a replace, which would lose Bifrost's data and the IP Cloudflare points at.
pulumi.Protect(true),
pulumi.IgnoreChanges([]string{"userData", "image"}),
```

`IgnoreChanges` means editing cloud-init or the image name never produces a diff on a running server. `Protect` means any change that *would* replace it fails the update instead of quietly building a new box with a new IP and empty Docker volumes (Authentik's database, NetBird's peer store, Traefik's ACME account). Replacing Bifrost is a deliberate act: unprotect, replace, then update everything that knows the old IP.

**Cloud-init** ([cloud-init-hetzner.yml](../../core/cloud/cloud-init/cloud-init-hetzner.yml)) is deliberately thin: system upgrade, Docker's apt repo, Docker Engine with the compose plugin, `jq`, `yq` and `lazydocker`. No application config lives there, because it would never be applied again.

### Secrets: from SOPS to one file per container

`bifrostEnvFiles` in `hetzner.go` is the whole map from SOPS keys to files:

| File under `env/` | Consumer | Holds |
|---|---|---|
| `traefik.env` | `traefik` | Cloudflare token as `CF_DNS_API_TOKEN` (ACME DNS-01) |
| `authentik-postgres.env` | `authentik-postgres` | database password |
| `authentik-server.env` | `authentik-server` | secret key, DB password, bootstrap token |
| `authentik-worker.env` | `authentik-worker` | secret key, DB password |
| `netbird-agent.env` | `netbird-agent` | setup key for the VPS routing peer |
| `netbird-proxy.env` | `netbird-proxy` | NetBird personal access token (optional) |
| `bootstrap.env` | `bootstrap.sh` only | NetBird datastore key, relay secret, owner password |

Each entry is a `secretVar{envKey, fileKey, require}`: the name in SOPS, the name the consumer expects, and whether an empty value is fatal. The renames matter, for example SOPS's `AUTHENTIK_TOKEN` becomes `AUTHENTIK_BOOTSTRAP_TOKEN`, which Authentik turns into the `akadmin` API token on first boot. The `authentik` stack later uses the same SOPS value to talk to that API, so a rebuilt Authentik accepts the same token without any manual step.

`writeBifrostEnv` writes each file with mode `0600` and logs only the key name and the value's length. The directory itself is `0700` and covered by the `*.env` rule in [.gitignore](../../.gitignore). Because every compose service names only its own `env_file`, Traefik never sees the database password and Authentik never sees the Cloudflare token.

### The trigger: a hash of configs *and* secrets

`computeBifrostHash` walks `./cloud/bifrost`, feeding each file's path and contents into one SHA-256. The env files are inside that directory, so the digest changes when a config file changes **or** when a secret in SOPS changes. Pulumi stores only the digest as the trigger of `bifrost-bootstrap`; rotating a password produces a new digest, a diff on that resource, and a bootstrap run, without the value ever reaching state.

The same walk refuses any dot-prefixed `*.env` file (an older layout used `.secrets.env`): the whole directory is copied to the VPS, so a stray secrets file would ship. `bootstrap.sh` also deletes the old shared `.env` and `.secrets.env` on the server.

`generateTraefikPublicServices` runs before the hash, so adding a public service also changes the digest. More on that below.

### What runs on the VPS

[docker-compose.yml](../../core/cloud/bifrost/docker-compose.yml) defines one bridge network, `bifrost_net` (`172.30.0.0/24`), and these services:

| Service | Role | Notes |
|---|---|---|
| `traefik` | TLS termination, routing, ForwardAuth | fixed IP `172.30.0.10`; publishes 80 and 443; file provider only |
| `netbird-server` | NetBird management, signal, relay, STUN, embedded Dex | publishes 3478/udp; config from `netbird/config.yaml` |
| `netbird-dashboard` | NetBird web UI | behind Traefik |
| `netbird-proxy` | NetBird expose (TCP passthrough for `proxy.` names) | started only when its token is set |
| `netbird-agent` | the VPS's own WireGuard peer, `bifrost-agent` | `network_mode: host`, `NET_ADMIN`; peer state on a volume |
| `gatus` | public status page at `uptime.` | `extra_hosts` points public names at Traefik's internal IP |
| `authentik-postgres`, `authentik-server`, `authentik-worker` | SSO broker and ForwardAuth endpoint | server's 9000 bound to `127.0.0.1` for health polling |

Traefik's routes are files in [traefik/dynamic/](../../core/cloud/bifrost/traefik/dynamic/services.yml), watched for changes, with no Docker label discovery. [traefik.yml](../../core/cloud/bifrost/traefik/traefik.yml) redirects 80 to 443, applies an HSTS middleware to every HTTPS router, disables timeouts so NetBird's gRPC streams survive, and defines one ACME resolver, `cloudflare-dns`, which solves DNS-01 with the token from `traefik.env`. The VPS gets its own certificates this way, independent of cert-manager in the cluster ([TLS](tls.md) covers that side).

`netbird-agent` uses the host network so `wt0` and its routes exist where Traefik's traffic is routed. Why that matters, and what happens after the packet enters `wt0`, is in [the packet journey](packet-journey.md#4-bifrost-agent-puts-it-into-the-tunnel).

### bootstrap.sh: ordered, gated, re-runnable

[bootstrap.sh](../../core/cloud/bifrost/bootstrap.sh) runs as root on every create and every trigger change. It is written so a re-run on a live box changes nothing that is already right.

```text
preflight      wait for cloud-init; check docker compose; check required secrets by length
harden_host    sshd drop-in (key-only), fail2ban, unattended-upgrades
1  traefik                          up --remove-orphans, wait healthy
2  authentik-postgres               wait healthy
3  authentik migrate                one-off container, before the server starts
4  authentik-server + worker        wait healthy (up to 300s)
   process_netbird_config           substitute secrets into netbird/config.yaml
5  netbird-server + dashboard       wait healthy
6  netbird-agent                    only if NB_SETUP_KEY is present
7  netbird-proxy                    only if NB_PROXY_TOKEN is present, force-recreate
8  gatus
```

A few choices worth seeing:

- **`wait_healthy`** polls `docker inspect` until the container is running and either healthy or has no healthcheck. On timeout it prints the last 30 log lines and exits non-zero, so the Pulumi `Command` fails and `up` reports the error instead of finishing green with a broken service.
- **Migrations run in isolation** (`compose run --rm --no-deps authentik-server migrate`) before the server and worker start, so on an upgrade neither crash-loops querying tables that do not exist yet.
- **`--remove-orphans`** on the first `up` clears containers for services that were deleted from the compose file. Without it, a removed service keeps running forever, because every other `up` names services explicitly.
- **SSH hardening validates before it applies.** The drop-in is named `10-…` so sshd reads it before cloud-init's `50-…`; `sshd -t` checks it and the file is removed if sshd rejects it; the reload keeps the session running the script. Root keeps key login because Pulumi connects as root.

### The sed substitution

NetBird reads `config.yaml` verbatim; it does not expand `${VAR}`. So [netbird/config.yaml](../../core/cloud/bifrost/netbird/config.yaml) in git holds three literal placeholders, and `process_netbird_config` fills them on the server just before `netbird-server` starts:

```bash
sed \
  -e 's|${NB_RELAY_SECRET}|'"${relay}"'|g' \
  -e 's|${NB_DATA_STORE_KEY}|'"${store}"'|g' \
  "$cfg" > "$tmp" && mv "$tmp" "$cfg"
```

The two keys are base64, whose alphabet (`A–Z a–z 0–9 + / =`) contains nothing special to `sed` when `|` is the delimiter. The third placeholder, the local owner's password, is different: NetBird wants a **bcrypt hash**, which looks like `$2b$10$…/…`. `$` and `/` are exactly what breaks a `sed` replacement, so the script hashes the password with Python's `bcrypt` and substitutes it with a plain Python `str.replace`. Both values are passed through environment variables, not command-line arguments, so they do not show in the process list.

The substitution edits the copy under `/etc/bifrost` in place. If the placeholders are already gone, nothing matches and the file is unchanged, which is what makes the step safe to re-run.

### Things the first run cannot do for itself

Some values only exist after the services they configure are running:

- **`NB_PROXY_TOKEN`** is a personal access token created in the NetBird UI. Until it is in SOPS, `writeBifrostEnv` skips it (`require: false`), step 7 is skipped, and the script prints how to create it.
- **`NB_BIFROST_SETUP_KEY`** is a reusable setup key from the NetBird UI. It is also `require: false`: on a first build the env file is written without it, step 6 skips `netbird-agent`, and the script prints a boxed warning that public cluster routes are unreachable until the key is added.
- **The Authentik connector inside NetBird** is configured once in the NetBird UI. NetBird's combined server always issues tokens from its own embedded Dex; Authentik is added as an identity provider *behind* it, not as the issuer. Both `bootstrap.sh` and the config's header print the steps.

Two more env files are read by compose but not generated: `netbird/dashboard.env` and `netbird/proxy.env`. They hold no secrets (endpoints, the public `netbird-dashboard` client ID, the proxy domain), so `.gitignore` exempts them from its `*.env` rule and they are committed like any other config.

### The cloudflare stack

`ManageCloudflare` creates only A records, all with `Proxied: false` and `Ttl: 1` (Cloudflare's "automatic"):

| Name | Points at | Why |
|---|---|---|
| `*` | the Gateway LB IP (`cluster.gateway_ip`) | every app is LAN-only by default |
| the Proxmox host name | Proxmox's LAN IP | LAN-only; the name exists for its certificate |
| `auth`, `netbird`, `proxy`, `uptime` | the VPS (`hetzner.vps_ip`) | Bifrost's own services, always public |
| `*.proxy` | the VPS | NetBird expose names; `proxy` exists, so `*` cannot cover them |
| each `publicServices` entry | the VPS | opt-in public cluster apps |

The wildcard is the "private by default" switch: an app gets an HTTPRoute in the cluster and is reachable on the LAN with no DNS change at all. Making it public is an override record, which is why `*.proxy` needs its own wildcard, by the second rule in section 5.

`Proxied: false` is required by this design, not a preference. The wildcard points at a private address Cloudflare could never reach; `proxy.` and `*.proxy.` are TLS passthrough routes chosen by SNI in Traefik, which only work if the client's TLS reaches Traefik untouched; and NetBird's management and signal are long-lived gRPC streams on `netbird.`.

### The publicServices toggle

```go
var publicServices = []PublicService{
	// Grafana runs its own Authentik OIDC login, so forwardauth would only add a second prompt.
	{Name: "grafana", SkipAuth: true},
}
```

One list, read by **both** stacks:

- `cloudflare` creates `public-svc-<name>`, an A record to the VPS.
- `hetzner` regenerates `traefik/dynamic/public-services.yml` with a router for `Host(<name>.<domain>)` to the `k8s-gateway` service (`http://192.168.1.220`), using the `cloudflare-dns` resolver, and adds the `authentik-forwardauth` middleware unless `SkipAuth` is set.

Making an app public, or private again, is therefore an edit to that slice and **two** applies. The generated file is gitignored and hot-reloaded by Traefik's file watcher, so the VPS side needs no container restart. How ForwardAuth and in-app OIDC differ is in [SSO and OIDC](sso-oidc.md#forwardauth-at-traefik-on-the-vps).

### Stack order

The IP Cloudflare uses is not read from the `hetzner` stack's outputs; it is `vps_ip` in `config.yml`, and the same address is written as a literal in several Bifrost files. The stacks share no state, so ordering is a procedure, not a dependency Pulumi enforces:

1. `just core hetzner preview`, then `up`: firewall, server, copy, bootstrap. The DNS-01 challenge works before any A record exists, so Traefik can already get certificates.
2. If the server is new, put its IP in `hetzner.vps_ip`.
3. `just core cloudflare preview`, then `up`: the names now resolve to the VPS.
4. `just core authentik preview`, then `up`: it calls Authentik's API at `https://auth.<domain>`, so it needs the `auth` record and a running Authentik.

For a `publicServices` change on a running box, the order is the same two first stacks: `hetzner` adds the Traefik router, `cloudflare` sends the name to the VPS. Run in the other order, the name points at a VPS that has no router for it yet.

## The incident, explained

The 504s were the third layer missing a step. Compose defined `netbird-agent`, but the bootstrap at the time never started it. Traefik's `k8s-gateway` backend is `http://192.168.1.220`, and with no NetBird peer on the VPS host there was no route to `192.168.1.0/24`. Every public cluster route timed out at Traefik. Bifrost's own services (`auth`, `netbird`, `uptime`) were fine, because they never leave the Docker network, which made the failure look like a cluster problem.

The fix added step 6 to `bootstrap.sh`, with its setup-key gate and instructions. Two parts of today's code close the same kind of gap:

- the first `compose up` runs with `--remove-orphans`, because starting services by name also means *not* stopping services that were removed;
- a missing setup key is never silent: pre-flight flags it, and step 6 prints that public cluster routes are unreachable and how to create the key.

The general rule: when provisioning starts services by name, the list of names *is* the deployment. A service defined but never named is not deployed.

## Hands-on

Read-only checks, run from the repo root or on the VPS over SSH.

```bash
# What the two stacks would change, without changing anything (run by you; decrypts SOPS).
just core hetzner preview
just core cloudflare preview

# Which names are public? A public IP means the VPS; 192.168.1.220 means LAN-only.
dig +short grafana.madhan.app
dig +short headlamp.madhan.app       # no record of its own: the wildcard answers
dig +short something.proxy.madhan.app

# Which routers did hetzner.go generate from publicServices?
cat core/cloud/bifrost/traefik/dynamic/public-services.yml

# On the VPS: service state, and the bootstrap's view of it.
ssh root@<vps_ip> 'docker ps --format "table {{.Names}}\t{{.Status}}"'

# On the VPS: are the NetBird placeholders filled? Prints the count only, never the values.
ssh root@<vps_ip> 'grep -c "\${NB_" /etc/bifrost/netbird/config.yaml || true'

# On the VPS: does the host have a route home through the tunnel?
ssh root@<vps_ip> 'ip route show table 7120'

# On the VPS: is SSH key-only?
ssh root@<vps_ip> 'sshd -T | grep -E "^(passwordauthentication|permitrootlogin)"'
```

A `grep -c` of `0` means all three placeholders were substituted. Do not `cat` the file: once processed it holds the relay secret and datastore key.

## Takeaways

- Put only "install once" work in cloud-init, and make everything else an idempotent script that a content hash re-runs. Protect the server and ignore its user data, so rebuilding Bifrost is a decision, not a diff.
- Hash secrets into the trigger, never store them: rotating a value in SOPS re-runs the bootstrap while Pulumi state holds only a digest.
- One env file per consumer keeps each container's blast radius to its own credentials.
- A public LAN wildcard plus explicit overrides makes "private" the default and "public" an opt-in record. A name under an existing name needs its own wildcard.
- `publicServices` drives both DNS and Traefik, so public exposure is one edit and two stack applies: `hetzner` first, then `cloudflare`.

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
- **A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles** (this guide)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
