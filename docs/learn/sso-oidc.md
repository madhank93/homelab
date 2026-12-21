# One login for everything: OIDC and Authentik from first principles

How OAuth2 and OpenID Connect give a homelab one GitHub-backed login for Grafana, Argo CD, Harbor, Headlamp and the Kubernetes API itself.

After an Authentik upgrade, logging in to the Homepage dashboard stopped working. Authentik answered every attempt with `invalid_request`. The app config had not changed; the identity provider had started checking something new. The fix turned out to be one field per application, but finding it meant understanding what the identity provider actually checks when an app sends you to it. This post builds that understanding from the bottom up.

## First principles

### Authentication is not authorization

Two different questions get asked every time you open an admin UI:

- **Authentication**: who are you? This is answered by proving something: a password, a key, a session cookie, a signed token.
- **Authorization**: now that I know who you are, what may you do? This is answered by policy: an RBAC binding, an "Admin" role, an allow list.

Every self-hosted app ships both, usually as a local user table with passwords and roles. With ten apps, that is ten password databases and ten places to remove someone. Single sign-on moves the first question to one place, the **identity provider (IdP)**, and lets each app keep answering the second question for itself, using facts the IdP hands over.

### Why not just share a cookie or a password?

The apps live on different hostnames, are written by different people, and do not trust each other. Grafana cannot read Argo CD's session, and you do not want Harbor to ever see your GitHub password. What is needed is a way for an app (the **relying party**, or client) to learn "this browser belongs to user X" from the IdP without handling the user's credentials. That is what OAuth2 gives you, and OpenID Connect (OIDC) is the thin layer on top that makes it about identity.

### OAuth2 authorization code flow, step by step

Picture Grafana as the client and Authentik as the IdP.

```text
 Browser                Grafana (client)                  Authentik (IdP)
    |  GET /login           |                                   |
    |---------------------->|                                   |
    |  302 to /authorize?client_id=..&redirect_uri=..&scope=..&state=..
    |<----------------------|                                   |
    |  GET /application/o/authorize/ ...                        |
    |---------------------------------------------------------->|
    |              login (GitHub), consent, policy checks       |
    |  302 to redirect_uri?code=abc&state=..                    |
    |<----------------------------------------------------------|
    |  GET /login/generic_oauth?code=abc                        |
    |---------------------->|                                   |
    |                       |  POST /token  code + client_id + client_secret
    |                       |---------------------------------->|
    |                       |  { id_token, access_token, [refresh_token] }
    |                       |<----------------------------------|
    |                       |  verify id_token signature (JWKS) |
    |  session cookie       |                                   |
    |<----------------------|                                   |
```

1. **Redirect.** Grafana does not ask for a password. It redirects the browser to Authentik's `/authorize` endpoint with its `client_id`, the `redirect_uri` it wants the answer sent to, the `scope` it is asking for, and a random `state` value it will check later to stop cross-site request forgery.
2. **Authenticate and consent.** Authentik checks whether the browser already has an Authentik session. If not, the user logs in (here: "Login with GitHub"). Authentik then runs the application's policies (is this user allowed into this app at all?) and, depending on the flow, shows a consent screen.
3. **Code.** Authentik redirects the browser back to the `redirect_uri` with a short-lived, single-use **authorization code**. The redirect URI must exactly match one registered for that client; otherwise an attacker could ask for the code to be sent to their own site.
4. **Token exchange.** Grafana's backend, not the browser, POSTs the code to Authentik's `/token` endpoint together with its `client_id` and **client secret**. This back-channel step is why the code alone is useless if it leaks from the browser: only the real client knows the secret. A client that can keep a secret is called **confidential**; a browser-only app that cannot is **public** and relies on PKCE instead. Grafana here uses both.
5. **Tokens.** Authentik returns an **access token** (for calling APIs), an **ID token** because the `openid` scope was requested, and a **refresh token** (to get new tokens without a new login) only if the client also asked for `offline_access`.

Plain OAuth2 stops at "here is an access token for some API". OIDC adds the ID token, a statement about who logged in.

### The ID token is a signed JWT

An ID token is a JSON Web Token: three base64url parts, `header.payload.signature`. The payload is a set of **claims**:

```json
{
  "iss": "https://auth.madhan.app/application/o/grafana/",
  "aud": "<client id>",
  "sub": "<stable user id>",
  "exp": 1762870000,
  "email": "<email>",
  "preferred_username": "<username>",
  "groups": ["grafana-admins"]
}
```

The client must not trust these just because they arrived over TLS. It checks:

- `iss` equals the issuer it was configured with,
- `aud` contains its own client ID (a token minted for Harbor is not valid for Grafana),
- `exp` is in the future,
- the **signature** is valid.

For the signature, the client fetches the IdP's discovery document at `<issuer>/.well-known/openid-configuration`, which points at a **JWKS** URL: the IdP's public keys. The JWT header names the key (`kid`) and algorithm (`RS256` and similar). The client verifies with the public key; only the IdP holds the private key. If the IdP instead signs with a shared secret (`HS256`), only someone holding the client secret can verify it, which breaks clients that expect an asymmetric key.

### Scopes decide which claims you get

Scopes are the client asking for bundles of claims. `openid` makes it OIDC at all; `email` and `profile` add those claims; `offline_access` allows a refresh token. `groups` is not a standard OIDC scope. It is a custom one, and the IdP has to be told what it returns. It is also the bridge between the two halves of this post: authentication happens at the IdP, but the `groups` claim is what each app uses for authorization.

### Proxy-level auth for apps without SSO

Some apps have no OIDC support, or have their own login you do not want to expose. For those, a reverse proxy can sit in front and ask the IdP, on every request, "is this request logged in?" before forwarding it. That is **ForwardAuth**. The app never sees a token; it only sees requests the proxy already let through. It is coarse (all or nothing per route), but it protects anything.

## How this homelab wires it

### Authentik as the IdP

[Authentik](https://docs.goauthentik.io/) runs as containers on the Bifrost VPS next to Traefik, configured by the Pulumi stack `authentik` in [core/cloud/authentik.go](../../core/cloud/authentik.go). Nobody has a local Authentik password: GitHub is registered as an OAuth source, so Authentik itself is an OAuth client of GitHub, and every other app is an OIDC client of Authentik.

```text
GitHub (upstream IdP)
   |  OAuth
Authentik on the VPS  ---- groups claim, signed ID tokens ----+
   |            |            |            |          |        |
Grafana      Argo CD      Harbor     Headlamp     Proxmox   Traefik ForwardAuth
                                    + kube-apiserver
```

### createOIDCApp: one function per client

Every app is declared with an `OIDCApp` value and handed to `createOIDCApp`, which creates three Authentik objects: an OAuth2 provider, an application, and optionally a policy binding. Trimmed:

```go
providerArgs := &authentik.ProviderOauth2Args{
    ClientId:               pulumi.String(app.ClientID),
    ClientType:             pulumi.String(clientType),
    AuthorizationFlow:      ac.FlowExplicit,
    PropertyMappings:       scopes,
    AllowedRedirectUris:    redirectMap,
    IncludeClaimsInIdToken: pulumi.Bool(true),
    GrantTypes:             pulumi.ToStringArray(grantTypes),
    // Without a key pair, ID tokens are HS256-signed with the client secret,
    // which NetBird cannot verify.
    SigningKey: ac.SigningKey,
}
```

The pieces map directly onto the flow above:

- `AllowedRedirectUris` is step 3's exact-match list. Each URI is `strict` unless it contains `*`, which switches it to regex matching.
- `GrantTypes` defaults to `authorization_code` and `refresh_token`.
- `SigningKey` is Authentik's built-in self-signed key pair, so ID tokens are RS-signed and verifiable from the JWKS.
- `PropertyMappings` is the scope list: `openid`, `email`, `profile`, `offline_access` and a claim-less `api` scope (which NetBird requests) for everyone, plus whatever the app adds.
- The `Slug` sets the issuer, `https://auth.madhan.app/application/o/<slug>/`, which is why each app's config below has a different issuer path.

The `groups` scope is a custom property mapping, a Python expression Authentik evaluates at token time:

```go
groupsMapping, err := authentik.NewPropertyMappingProviderScope(ctx, "scope-groups", &authentik.PropertyMappingProviderScopeArgs{
    ScopeName:  pulumi.String("groups"),
    Expression: pulumi.String(`return [group.name for group in request.user.ak_groups.all()]`),
}, pulumi.Provider(provider))
```

### Who gets in: AccessGroup and grafana_admins

Because any GitHub account can enroll in Authentik, "logged in" means very little on its own. So the admin apps set `AccessGroup`, and `createOIDCApp` adds a policy binding that makes Authentik refuse anyone outside that group in step 2, before a code is ever issued:

```go
_, err = authentik.NewPolicyBinding(ac.Ctx, fmt.Sprintf("binding-%s", app.ClientID), &authentik.PolicyBindingArgs{
    Target: application.Uuid,
    Group:  app.AccessGroup,
    Order:  pulumi.Float64(0),
}, pulumi.Provider(ac.Provider))
```

The group is `grafana-admins` (the name stuck from the first app that used it). Its members come from one line in [config/config.yml](../../config/config.yml), a list of emails under `grafana_admins`. `lookupGrafanaAdmins` resolves each email to an Authentik user and skips, with a warning, anyone who has never logged in, because the user object only exists after the first GitHub login.

So there are two gates, matching the two questions from the start: Authentik's policy binding decides whether you may log in to the app, and the app reads `groups` to decide what you may do.

### Grafana: generic_oauth and role mapping

[workloads/monitoring/grafana.go](../../workloads/monitoring/grafana.go) configures Grafana's generic OAuth client against the endpoints from the flow:

```go
"auth.generic_oauth": map[string]any{
    "scopes":      "openid email profile groups",
    "auth_url":    auth + "/application/o/authorize/",
    "token_url":   auth + "/application/o/token/",
    "api_url":     auth + "/application/o/userinfo/",
    "use_pkce":    true,
    "org_attribute_path":    "groups",
    "org_mapping":           fmt.Sprintf("grafana-admins:1:Admin *:%d:Viewer", publicOrgID),
    "role_attribute_path":   "contains(groups[*], 'grafana-admins') && 'Admin' || 'Viewer'",
    "role_attribute_strict": true,
},
```

The JMESPath expression is authorization from a claim: members of `grafana-admins` become Admin of the main org, everyone else a Viewer of a separate public org. Grafana is not bound to `grafana-admins` in Authentik (NetBird is the only other unbound app), so the viewer path is real. The login form is disabled; break-glass is the local admin via `grafana-cli`.

### Argo CD: oidc.config

Argo CD's settings live in [core/platform/argocd.go](../../core/platform/argocd.go):

```go
"oidc.config": pulumi.String(
    "name: Authentik\n" +
    "issuer: https://" + config.C.Host("auth") + "/application/o/argocd/\n" +
    "clientSecret: $argocd-oidc:clientSecret\n" +
    "requestedScopes: [openid, profile, email, groups]\n",
),
"policy.default": pulumi.String(""),
"policy.csv":     pulumi.String("g, grafana-admins, role:admin\n"),
"scopes":         pulumi.String("[groups]"),
```

Here Argo CD discovers the endpoints from the issuer instead of listing them. `scopes: [groups]` tells its RBAC which claim holds groups, and the empty `policy.default` means an SSO user outside `grafana-admins` gets no permissions at all.

### Harbor: CONFIG_OVERWRITE_JSON

Harbor keeps auth settings in its database, so [workloads/registry/harbor.go](../../workloads/registry/harbor.go) passes them as `CONFIG_OVERWRITE_JSON`, which harbor-core re-applies on every start. It sets `oidc_endpoint` to the Harbor issuer, `oidc_groups_claim: groups` and `oidc_admin_group: grafana-admins`. The secret appears in that JSON only as `$(OIDC_CLIENT_SECRET)`, expanded by the kubelet from an env var, so the rendered manifest never contains it.

### Headlamp: Kubernetes itself as the relying party

Headlamp is a Kubernetes web UI, and it is the most interesting case. Headlamp does the browser login with a dedicated Authentik client (slug `kubernetes`), then passes the resulting ID token to the Kubernetes API as a bearer token. For that to work, the **kube-apiserver** has to be an OIDC relying party too. Talos sets its flags in the control-plane patch in [core/platform/talos.go](../../core/platform/talos.go):

```yaml
cluster:
  apiServer:
    extraArgs:
      oidc-issuer-url: https://auth.madhan.app/application/o/kubernetes/
      oidc-client-id: <the Headlamp client ID>
      oidc-username-claim: preferred_username
      oidc-username-prefix: "oidc:"
      oidc-groups-claim: groups
      oidc-groups-prefix: "oidc:"
```

The API server does exactly the checks listed earlier: issuer, audience (that client ID), expiry, signature from Authentik's JWKS. It never talks to Authentik during a request beyond fetching keys. The prefixes stop an OIDC group called `system:masters` from ever meaning anything. Authorization is then plain RBAC on the prefixed group, in [workloads/management/headlamp.go](../../workloads/management/headlamp.go):

```go
Subjects: &[]*k8s.Subject{
    {Kind: jsii.String("Group"), Name: jsii.String("oidc:grafana-admins"), ApiGroup: jsii.String("rbac.authorization.k8s.io")},
},
```

That binds `oidc:grafana-admins` to `cluster-admin`. A down Authentik only blocks new OIDC logins; certificate-based kubeconfig access is unaffected.

### ForwardAuth at Traefik on the VPS

Public routes into the cluster go through Traefik on the VPS. [core/cloud/bifrost/traefik/dynamic/services.yml](../../core/cloud/bifrost/traefik/dynamic/services.yml) defines the middleware:

```yaml
middlewares:
  authentik-forwardauth:
    forwardAuth:
      address: "http://authentik-server:9000/outpost.goauthentik.io/auth/nginx"
      trustForwardHeader: false   # Traefik is the edge; never trust client X-Forwarded-*
      authResponseHeaders:
        - X-authentik-username
        - X-authentik-groups
        - X-authentik-email
```

On the Authentik side, `createHomelabForwardAuth` creates a proxy provider in `forward_domain` mode with cookie domain `.madhan.app`, so one login covers every subdomain. Routes are generated (by `generateTraefikPublicServices` in [core/cloud/hetzner.go](../../core/cloud/hetzner.go)) from `publicServices` in [core/cloud/cloudflare.go](../../core/cloud/cloudflare.go); each gets `middlewares: [authentik-forwardauth]` unless it sets `SkipAuth`. Grafana does set it, because it runs its own OIDC login and ForwardAuth would only add a second prompt. Grafana is currently the only entry, so today no public route actually passes through ForwardAuth.

The trade-off: ForwardAuth protects an app that knows nothing about identity, but the app cannot map groups to roles. In-app OIDC gives per-user roles, but only for apps that implement it.

### Where client secrets travel

The client secret is the one value both sides must share. It never sits in git in plain text. Each app's secret starts as an entry such as `<APP>_OAUTH_CLIENT_SECRET` in the SOPS-encrypted bootstrap file, and `just core <stack>` injects it into Pulumi's environment with `sops exec-env`. From there it takes one of three paths:

```text
SOPS file --sops exec-env--> Pulumi (authentik stack) --> Authentik provider (the IdP's copy)
    |
    +--just openbao-setup seed--> OpenBao secret/<app> --CSI driver--> pod env / file
    |                                                    (Grafana, Homepage, Harbor, Headlamp)
    |
    +--Pulumi (platform stack)--> Kubernetes Secret argocd-oidc   (Argo CD)
```

Argo CD is the exception because Argo CD is what deploys OpenBao; it cannot depend on it. Proxmox, outside the cluster, gets its realm key straight from Pulumi.

## The incidents, explained by the mechanism

### invalid_request on every login

- **Symptom:** Homepage login fails at Authentik with `invalid_request` after an Authentik upgrade.
- **Real cause:** Authentik 2026.5 added a per-provider list of allowed grant types. Upstream migrates existing providers to allow every grant type, but the providers here were managed by an older Terraform-bridged provider that did not know the field, and they ended up allowing none, so the authorization code grant was refused.
- **Fix:** move to a provider version that knows the field, and have `createOIDCApp` always send `authorization_code` and `refresh_token` (NetBird adds `device_code` for its CLI).
- **Prevention:** the default lives in one function, with a comment saying why, so no app can be created without it.

### redirect_uri mismatch

The registered URI is matched exactly: scheme, host, port and path. Two cases in this homelab show where that bites. Grafana builds its callback from `server.root_url`; TLS terminates before Grafana, so without it set to the `https://` public name, it sends an `http://` callback that Authentik rejects. Proxmox redirects back to its own origin including `:8006`, so the registered URI carries the port.

### Logged in, but "user has no admin role"

This is the authorization half failing while authentication succeeds. Either the user is not in `grafana-admins` (add their email to `grafana_admins` after their first login and re-run the authentik stack), or the `groups` claim never arrived: the provider lacks the groups mapping, or the app did not request the `groups` scope. Decoding the ID token and looking for `groups` separates the two.

A related Grafana one: after an Authentik account was recreated, the same person came back with a new `sub`, and Grafana failed with "User sync failed" because it links users by `sub`. Setting `oauth_allow_insecure_email_lookup` lets Grafana link by email, which is safe here only because Authentik is the single IdP.

## Hands-on

These are read-only and work against any OIDC provider; substitute your own issuer.

1. **Read the discovery document.** Confirm the issuer and endpoints the client will use.
   ```bash
   curl -s https://auth.example.com/application/o/<slug>/.well-known/openid-configuration \
     | jq '{issuer, authorization_endpoint, token_endpoint, jwks_uri, grant_types_supported}'
   ```
   The `issuer` must match the client config character for character, trailing slash included.

2. **Look at the signing keys.** Check `kty` and `alg`; an empty key set means tokens are not asymmetrically signed.
   ```bash
   curl -s "$(curl -s https://auth.example.com/application/o/<slug>/.well-known/openid-configuration | jq -r .jwks_uri)" | jq '.keys[] | {kid, kty, alg}'
   ```

3. **Decode an ID token you already have** (for example from the browser dev tools during a login). This shows claims; it does not verify the signature.
   ```bash
   jq -R 'split(".")[1] | gsub("-";"+") | gsub("_";"/") | @base64d | fromjson | {iss, aud, exp, groups}' <<< "$ID_TOKEN"
   ```

4. **Check the API server flags** on a Talos control plane.
   ```bash
   talosctl -n <control-plane-ip> get staticpods kube-apiserver -o yaml | grep -- '--oidc'
   ```

5. **Check what RBAC says an OIDC group may do**, using impersonation.
   ```bash
   kubectl auth can-i '*' '*' --as=oidc:someone --as-group=oidc:grafana-admins
   kubectl get clusterrolebindings -o wide | grep oidc:
   ```

## Takeaways

- Authentication and authorization are separate jobs: the IdP proves who you are, each app (or RBAC) decides what you may do from the `groups` claim.
- The authorization code is useless without the client secret, and the redirect URI is matched exactly; most login failures are one of those two not lining up.
- An ID token is only trustworthy after checking issuer, audience, expiry and signature against the IdP's JWKS. Asymmetric signing keys let any client, including the kube-apiserver, do that alone.
- Gate admin apps at the IdP with a group policy, because "can log in with GitHub" is true for everyone on the internet.
- ForwardAuth covers apps with no SSO; in-app OIDC gives per-user roles. Use the proxy as the default and turn it off only for apps that do their own login.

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
- **One login for everything: OIDC and Authentik from first principles** (this guide)
- [Who answers port 53? DNS in a home network and a cluster from first principles](dns.md)
- [Three control planes, one VIP: Kubernetes HA, etcd quorum and watches from first principles](control-plane-ha.md)
- [A front door you can rebuild: the Bifrost VPS and Cloudflare DNS from first principles](bifrost.md)
- [Incident replays: five homelab outages and the mechanism behind each](incident-replays.md)
