# Policy: limits per principal class, images and tiers

One admin-owned document, stored in the ConfigMap `berth-system/berth-policy`: `berth admin policy apply FILE` (needs rights on that namespace),
`berth admin policy show`, `berth admin policy check`. Without a policy the built-in defaults apply (grace 30 s / idle 5 min / ttl 8 h, with maxima of 10 min /
1 h / 24 h).

A principal's **class** comes from, in this order:

1. **Their groups.** A class may list identity-provider groups: `classes.agent.groups: [ci-bots]`. The client reads the groups the cluster reports
   for the caller (SelfSubjectReview), and the admission policy reads `userInfo.groups` of the requester, so moving someone between classes is a
   change in the identity provider and takes effect at the next `berth up`. A person whose groups match two classes gets an error, not a guess:
   list each group under one class only (`berth admin policy check` warns).
2. **The label `berth/class` on their namespace.** Only someone with rights on the namespace can set it, so it is the admin's, not the person's.
3. `human`.

```yaml
defaults:
  grace: 30s            # wait after the last shell closes
  idle: 5m              # wait for the first shell (berth's own setup of the lease is not a shell; the wait counts from its end)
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

## Tiers and images

Tiers and images are two separate objects in the policy, not something compiled into the client.

A **tier** is a size and a place to run. It has no image:

```yaml
tiers:
  x86-4: {cpu: "4", memory: 8Gi, node_selector: {berth/lease-node: "true", kubernetes.io/arch: amd64},
          tolerations: [{key: berth/lease, operator: Equal, value: "true", effect: NoSchedule}]}
  arm-4: {cpu: "4", memory: 8Gi, node_selector: {berth/lease-node: "true", kubernetes.io/arch: arm64},
          tolerations: [{key: berth/lease, operator: Equal, value: "true", effect: NoSchedule}]}
```

- `cpu` and `memory` are the container limits. `node_selector` and `tolerations` say where the pod may run. The platform of a tier is the
  `kubernetes.io/arch` in its node selector; there is no `--platform` flag, because the tier decides it.
- Names are lower case letters, digits and `-`. `berth tier ls` lists the tiers, smallest first.
- With no `tiers:` section the built-in `tiny` (1 CPU, 1Gi), `4cores` (3500m, 6Gi) and `16cores` (15, 26Gi) apply, with no placement, for a cluster that
  has no policy at all. A built-in tier named in `tiers:` keeps its size when the entry only adds a place. **A policy that has `images:` must define its
  own `tiers:`**: `berth admin policy check` warns when it does not.
- `allowed_tiers` (a class, or `defaults`) limits the tiers a class may use, and `tiers:` under `defaults` and a class (timers, quota) take any tier name;
  `berth admin policy check` warns about a name that is not defined.

An **image** is what people start: a name, a pinned reference, the tier `berth up NAME` takes, and the tiers it is vetted for:

```yaml
images:
  debian13:  {image: "public.ecr.aws/docker/library/debian:13@sha256:db311a28...", tier: x86-4, tiers: [x86-4, arm-4]}
  alpine322: {image: "public.ecr.aws/docker/library/alpine:3.22@sha256:49340b34...", tier: x86-4, tiers: [x86-4, arm-4]}
```

- `berth up debian13` starts the image in its own `tier`. `berth up debian13 --tier arm-4` picks another tier from its `tiers:` list; a tier that is not in the
  list is refused, and the message lists the ones that are. An unknown image name is refused too, with the list of images.
- `tier` is required and must be in `tiers`. `tiers` lists only tiers that exist. `berth admin policy check` warns about every mistake of this kind.
- A class may be limited to some images with `allowed_images` (a class, or `defaults`; a class's list replaces the one in `defaults`; no list means every
  image), the same way `allowed_tiers` works. `berth image ls` shows a person only the images their class may use (`--all` shows the others, with the reason).
- A person never names a reference: the image name stands for it. `BERTH_IMAGE` works on a kind cluster only, and replaces the **reference** only:
  the image name and the tier are still chosen and checked the way they are on a real cluster, so the tests are shaped like the real thing.
  A cluster whose policy names no images takes the reference from `BERTH_IMAGE` and has no image name (`berth up` with no argument).

**Removed:** the tier's `image:` and the scope-level `image:` (`defaults.image`, `classes.C.image`, `tiers.T.image`) no longer exist. There is no shim: `berth admin policy check`
and the chart say what to write instead (an entry under `images:`).

The chart enforces it: a pod's `berth/image` label names an image its class may start; every container runs exactly that image's reference; its
`berth/tier` label is one of the image's tiers; the limits are at most the tier's; and the pod has that tier's node selector and tolerations and no others,
because a toleration of its own would let it land on any tainted pool. It may not name its node, which skips the scheduler and with it the taints.
`admission.allowedImagePrefixes` stays as an escape hatch: a container image that starts with one of the prefixes is accepted in place of the reference
(a local cluster loads its own build). With no `images:` in the policy, the prefixes alone limit the images, and with neither any image is allowed.

`overlay:` (top level) turns on the overlay: `image` is the berth-tools image and `mode` is `volume` (default) or `copy`. With it a lease runs the person's own
image with berth's tools added at start; without it the image must have berth baked in. See [overlay.md](overlay.md).

`toolbox:` (top level) turns on the tools: `image` is the berth-toolbox image (needs `overlay:` in volume mode). `tools:` (in `defaults` or a class, not a tier) is
`{allowed: [...], default: [...]}`: the tools a class may ask for with `berth up --tools`, and the ones a lease gets when it asks for nothing; the class's value wins over `defaults`,
each of the two separately, and absent means every tool and the default set (git, curl, ssh, rsync, jq, yq, nvm, uv). See [toolbox.md](toolbox.md).

`sudo: allow | deny` (in `defaults` or in a class, not in a tier) says whether leases of a class may ask for sudo with `berth up --sudo`. The class's value
wins over `defaults`; the default is `deny`, for humans and agents alike. It needs the overlay.

`tun_path:` (top level) is where on the node the lease mounts `/dev/net/tun` from; the default is `/dev/net/tun`. On a real node (EKS and others) `/dev` is
devtmpfs, which cannot be idmapped, so a user-namespace pod cannot mount from it. Put the device on the node's root disk (a filesystem that supports idmapped mounts and is not mounted `nodev`; not `/run`, which is `nodev`, so the device mounts but cannot be opened) and name it here, for example
`/var/lib/berth-dev/net/tun`; the chart's `tunDevice` DaemonSet creates it on every node. Admission then allows exactly that path as a `hostPath`.

**Precedence**, most specific first: `classes.<class>.tiers.<tier>`, `classes.<class>`, `defaults.tiers.<tier>`, `defaults`. Each field is looked up
separately. `allowed_tiers`, `allowed_images` and `quota` are per class (falling back to `defaults`). A person may ask for less than the maximum (`BERTH_TTL`, or `lease:`
in their config); a larger request is clamped to `max_*` with a note. `berth info` shows what applies to you.

The quota is applied to the principal's namespace on every `berth up`.

`image_pull_secrets: [berth-pull]` (top level, not per class) names Secrets in `berth-system` that lease pods use to pull a private image. The
provisioner copies each into every berth namespace and the client adds them to the pod. The chart sets it for you; see the chart README.

**This is advisory until you enforce it.** The client applies the policy, but anyone who can create pods in their own namespace can bypass it.
Bind them with RBAC (no edit rights on their own `ResourceQuota` or on namespace labels) and an admission policy.
