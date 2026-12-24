# Policy: limits per principal class and tier

One admin-owned document, stored in the ConfigMap `berth-system/berth-policy`: `berth policy apply FILE` (needs rights on that namespace),
`berth policy show`, `berth policy check`. Without a policy the built-in defaults apply (grace 30 s / idle 5 min / ttl 8 h, with maxima of 10 min /
1 h / 24 h).

A principal's **class** comes from, in this order:

1. **Their groups.** A class may list identity-provider groups: `classes.agent.groups: [ci-bots]`. The client reads the groups the cluster reports
   for the caller (SelfSubjectReview), and the admission policy reads `userInfo.groups` of the requester, so moving someone between classes is a
   change in the identity provider and takes effect at the next `berth up`. A person whose groups match two classes gets an error, not a guess:
   list each group under one class only (`berth policy check` warns).
2. **The label `berth/class` on their namespace.** Only someone with rights on the namespace can set it, so it is the admin's, not the person's.
3. `human`.

```yaml
defaults:
  grace: 30s            # wait after the last shell closes
  idle: 5m              # wait for the first shell
  ttl: 8h               # hard limit (also Kubernetes' activeDeadlineSeconds)
  max_grace: 10m
  max_idle: 30m
  max_ttl: 12h
  quota: { pods: 3, cpu: 32, memory: 64Gi, storage: 100Gi }
  tiers:
    16cores: { ttl: 4h, max_ttl: 8h }       # the expensive tier: shorter by default
classes:
  human: {}
  agent:
    groups: [ci-bots]                       # members of this identity-provider group are class agent
    ttl: 1h
    max_ttl: 2h
    allowed_tiers: [4cores, 16cores]        # agents never get tiny
    quota: { pods: 10, cpu: 64 }
    tiers:
      16cores: { ttl: 30m, max_ttl: 1h }
```

`tun_path:` (top level) is where on the node the lease mounts `/dev/net/tun` from; the default is `/dev/net/tun`. On a real node (EKS and others) `/dev` is
devtmpfs, which cannot be idmapped, so a user-namespace pod cannot mount from it. Put the device on the node's root disk (a filesystem that supports idmapped mounts and is not mounted `nodev`; not `/run`, which is `nodev`, so the device mounts but cannot be opened) and name it here, for example
`/var/lib/berth-dev/net/tun`; the chart's `tunDevice` DaemonSet creates it on every node. Admission then allows exactly that path as a `hostPath`.

`image:` is the lease image (`defaults.image`, or per class or tier). The client uses it and nobody picks their own: there is no flag or variable
for it (except `BERTH_IMAGE` on a kind cluster, to try an image that is not in a policy yet). The chart makes admission allow exactly the images a
policy names. With no image in the policy `berth up` says so; there is no built-in default.

**Precedence**, most specific first: `classes.<class>.tiers.<tier>`, `classes.<class>`, `defaults.tiers.<tier>`, `defaults`. Each field, `image` included, is looked up
separately. `allowed_tiers` and `quota` are per class (falling back to `defaults`). A person may ask for less than the maximum (`BERTH_TTL`, or `lease:`
in their config); a larger request is clamped to `max_*` with a note. `berth limits` shows what applies to you.

The quota is applied to the principal's namespace on every `berth up`.

`image_pull_secrets: [berth-pull]` (top level, not per class) names Secrets in `berth-system` that lease pods use to pull a private image. The
provisioner copies each into every berth namespace and the client adds them to the pod. The chart sets it for you; see the chart README.

**This is advisory until you enforce it.** The client applies the policy, but anyone who can create pods in their own namespace can bypass it.
Bind them with RBAC (no edit rights on their own `ResourceQuota` or on namespace labels) and an admission policy.
