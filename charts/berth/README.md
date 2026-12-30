# berth Helm chart

The cluster side of berth. The berth client has no server: it creates objects with the caller's own credentials, so what this chart installs
(namespaces, RBAC, quotas, admission) is what actually enforces the policy.

```console
$ helm install berth oci://ghcr.io/marble-rnd/charts/berth --version 0.2.0 -n berth-system-install --create-namespace -f my-values.yaml
```

(From a checkout: `helm install berth charts/berth ...`, and set `provisioner.image` if the version in `Chart.yaml` has no published image. See
[docs/releasing.md](../../docs/releasing.md).) The chart creates `berth-system` itself, so install the release into a different namespace.

Requires Kubernetes 1.30 or later (ValidatingAdmissionPolicy is GA there). The cluster must also run user-namespace pods; see the main README.

## Two ways to have principals

- **Listed** (`principals:`): an admin lists each person or agent; the chart renders their namespace, quota and RBAC. Right for a few agents and
  service accounts.
- **Self-service** (`selfService.enabled`): nobody lists people. Members of `selfService.groups` (identity-provider groups) create their own
  namespace on their first `berth up`; the provisioner binds them to it. Right for people. The two can be used together.

Self-service runs the provisioner from `ghcr.io/marble-rnd/berth` (the chart defaults to the image with its own version), and needs usernames
that are emails, and the groups in the token. On EKS, map IAM identities to users and groups with access entries.

## What it creates

| Object | Purpose |
|---|---|
| Namespace `berth-system`, ConfigMap `berth-policy` | The policy (`policy:` in the values), read by the client. |
| Namespace `berth-<name>` per principal | Labels `berth/owner` and `berth/class`. |
| ResourceQuota `berth-limits` per principal | Sized from the policy for the principal's class, the same way the client sizes it. |
| Role and RoleBinding `berth-user` per principal | Run leases in the principal's own namespace: pods, exec, logs, ConfigMaps, Secrets, PVCs, Leases (the home lock). Read the quota and events. |
| ClusterRole and binding `berth-namespace-<name>` | `get` on that one namespace, by name, so the client can read its class. |
| Role and RoleBinding `berth-policy-reader` | `get` on `berth-system/berth-policy` only. |
| ValidatingAdmissionPolicy and binding `berth-pods` | Refuses lease pods that go beyond the policy (below). |
| Self-service only: ClusterRole `berth-user`, ClusterRole and binding `berth-self-service` | What a person may do in their namespace, and the right to create a namespace (admission narrows it to their own). |
| Self-service only: Deployment, ServiceAccount and RBAC `berth-provisioner` | Binds each new person to their namespace. |
| Self-service only: ValidatingAdmissionPolicy `berth-namespaces` | A person may create only `berth-<their name>`, with their username as subject and no class label. |
| Self-service only: ValidatingAdmissionPolicy `berth-quotas` | A person may write their quota, but not above their class's quota, and it must be unscoped, named `berth-limits` and set all four fields. |

A person gets no rights on namespaces, quotas or labels, so they cannot raise their quota or change their class. The client notices that it
cannot write the quota and leaves the chart's quota alone.

## Admission

Applies to every pod created in a namespace labelled `berth/owner`. It refuses a pod that:

- does not run in a user namespace (`hostUsers: false`), or uses the host network, PID or IPC namespace;
- is privileged, or adds capabilities, or mounts a hostPath other than `/dev/net/tun`;
- names no image of the policy (label `berth/image`), or one its class may not start (`allowed_images`), or a container that does not run that image's reference exactly;
- claims a tier (label `berth/tier`) that its class may not use, that the image is not vetted for (`images.NAME.tiers`), or has container limits above that tier's `tiers:` size;
- has no `activeDeadlineSeconds`, or one above the class's `max_ttl` plus 60 seconds (the client adds the 60);
- uses an image under an `admission.allowedImagePrefixes` prefix instead of the image's reference: that is accepted (the escape hatch, for a local build), and with no `images:` in the policy the prefixes alone limit the images (when that is set).

The class is the requester's: their groups (`classes.C.groups`), else the namespace's `berth/class` label, else `human`; two matching classes is
refused. Cluster admins (`admission.exemptGroups`) and the provisioner are exempt from the self-service rules.

The class limits follow the client's rules: `classes.C.tiers.T` over `classes.C` over `defaults.tiers.T` over `defaults`; a class the policy does not
list gets `defaults`; no `max_ttl` anywhere means 24h. The `tiers:` values must stay in step with the client's tiers (`internal/lease/spec.go`).

Trial it before enforcing: `admission.validationActions: [Warn]` (or `[Audit]`) reports violations without refusing anything.

Pod Security Admission cannot do this job: the lease pod runs with an unmasked `/proc` and unconfined seccomp, so it fails PSA's baseline level.
These policies are the guard instead.

## Values

See [values.yaml](values.yaml). `principals[].subjects` take Kubernetes `User`, `Group` or `ServiceAccount` subjects; on EKS, map IAM identities to
users or groups with access entries. `policy:` is the document `berth admin policy apply` takes ([docs/policy.md](../../docs/policy.md)); durations are
seconds or `30s` / `5m` / `8h`.

## Tiers and images

Tiers and images are separate policy objects. A **tier** is a size and a place to run (`node_selector`, `tolerations`; its platform is the
`kubernetes.io/arch` it selects). An **image** is what people start: a name, a pinned reference, the tier `berth up NAME` takes, and the tiers it is vetted
for. The built-in `tiny`, `4cores` and `16cores` come from `tiers:` in the values (sizes only); `policy.tiers` is laid over them, so one tier can be given
a place, or a new one added. Remove a built-in tier with `tiers.NAME: null` (top-level `tiers`, not `policy.tiers`). Images are written under
`policy.images` (the chart fails to render when an image lists a tier that is not defined, or a default tier that is not in its list). The merged tiers and
the images are what the client reads (the `berth-policy` ConfigMap) and what admission enforces: the pod's `berth/image` and `berth/tier` labels name an image
the class may start and a tier it is vetted for, every container runs that image's reference (or starts with an `admission.allowedImagePrefixes` prefix),
the size is at most the tier's, and the node selector and tolerations are the tier's, with no extra tolerations and no `nodeName`.

**Breaking:** `image:` on a tier and `defaults.image`, `classes.C.image`, `tiers.T.image` are gone; the chart refuses them and says what to write. See
[docs/policy.md](../../docs/policy.md).

For dedicated lease nodes, give the node pool the label `berth/lease-node: "true"` and the taint `berth/lease=true:NoSchedule`, point the tiers and
`tunDevice.nodeSelector` at them, and an arm64 pool is just a tier whose `node_selector` has `kubernetes.io/arch: arm64`.

## The overlay

`overlay.enabled: true` makes a lease run the person's own image (debian, ubuntu, alpine, node, python...) with berth's tools added by two init containers at
start, from the `berth-tools` image (`overlay.image`, default `ghcr.io/marble-rnd/berth-tools:<appVersion>`; `overlay.mode`: `volume` or `copy`). It is off
by default for now: with it off the policy has no `overlay:` and leases need images that have berth baked in. With it on, admission holds a lease to
exactly the overlay shape, and `sudo: allow` per class (in `policy.defaults` or `policy.classes.<class>`) decides who may use `berth up --sudo`. Needs
Kubernetes 1.31 or newer, and `mode: volume` needs 1.33 or newer. See [docs/overlay.md](../../docs/overlay.md).

## The toolbox

`toolbox.enabled: true` lets a lease mount tools (git, curl, ssh, rsync, jq, yq, nvm, uv, bash, zsh, micro, nano, vim, htop, gh, kubectl, eks-auth) from the `berth-toolbox` image: `berth up IMAGE --tools ...`, so the
base images can stay bare (debian, alpine). `toolbox.image` defaults to `ghcr.io/marble-rnd/berth-toolbox:<appVersion>`; pin it by digest like `overlay.image`.
It needs `overlay.enabled` and `overlay.mode: volume`, and is **off by default** (a lease then has what its image has). Which tools a class may ask for, and which it gets
by default, is `policy.defaults.tools` and `policy.classes.<class>.tools` (`{allowed: [...], default: [...]}`; absent means every tool allowed and the default set
git, curl, ssh, rsync, jq, yq, nvm, uv). Admission pins the toolbox image, allows a tool mount only as a read-only `/opt/berth-tools/NAME` from `tools/NAME` for a tool the class
may ask for, and refuses any other mount under `/opt/berth-tools`. See [docs/toolbox.md](../../docs/toolbox.md).

## The tun device on real nodes

Rootless Docker needs `/dev/net/tun`. A user-namespace pod cannot mount it from the node's `/dev`: that is devtmpfs, which cannot be idmapped, and
runc fails with `failed to set MOUNT_ATTR_IDMAP on /dev/net/tun`. kind is not affected, because `/dev` in a kind node is a tmpfs. On EKS and other
real clusters, put the device on the node's root disk (xfs or ext4: they support idmapped mounts and allow device nodes), and let the chart make it. Not on `/run`: it is mounted `nodev`, so the device mounts but opening it fails with `Permission denied`:

```yaml
tunDevice:
  enabled: true              # a DaemonSet that creates the device node on every node (MKNOD, write access to hostDir only)
  hostDir: /var/lib/berth-dev   # the device is made at <hostDir>/net/tun
  nodeSelector: {}           # for example {role: lease}
```

That is the only setting: the chart puts `tun_path` into the policy for you, and a `policy.tun_path` that says something else is refused, so the two can
never disagree.

Or create the device yourself in the node image or user data and leave `tunDevice` off; then set `policy.tun_path` to where you made it. Admission allows
exactly `/dev/net/tun` and the tun path as a `hostPath`.

## Private lease images

If the lease image is in a private registry (for example private GHCR), set `pullSecret`. The chart then keeps one registry credential,
`berth-system/berth-pull`, adds `image_pull_secrets: [berth-pull]` to the policy, and runs the provisioner to copy the Secret into every berth
namespace (chart-made and self-service). The client puts it on lease pods. A rotated credential reaches the namespaces at the next provisioner
resync (`provisioner.resync`, 10 minutes by default).

Where the credential comes from, pick one:

| Value | Use for |
|---|---|
| `pullSecret.externalSecret.enabled` | Production. An `ExternalSecret` builds it from your secret store (Vault); the token is never in Helm values. Needs External Secrets Operator. |
| `pullSecret.secret.create` | kind and tests. A plain Secret made from `secret.token` (or a whole `secret.dockerconfigjson`). The token is in the release values. |
| `pullSecret.enabled` | You make `berth-system/berth-pull` yourself. |

The provisioner is itself held in by an admission policy, `berth-provisioner-scope`: whatever its RBAC says, it may bind only `berth-user` and
`berth-pull-sync`, only in `berth-<name>` namespaces, and write only the pull secret (as a dockerconfigjson) there. Its right to write Secrets is
bound one namespace at a time, so it cannot read Secrets cluster-wide.

**Anyone who can read Secrets in a berth namespace can read this credential.** Kubernetes needs a pull secret in the pod's own namespace, and the
`berth-user` role lets a person read Secrets there. So the token must be able to read the lease image and nothing else: use a machine user that has
read access to that one package, not a personal token that can read every private package. With ECR on EKS, node IAM roles pull without any secret.

## EKS

Map IAM identities with [access entries](https://docs.aws.amazon.com/eks/latest/userguide/access-entries.html): `kubernetesGroups` on the entry give the
groups that `selfService.groups` and the policy's `classes.*.groups` match on, and a role (for example an IAM Identity Center permission set) can
be bound as a `principals[].subjects` entry.

**Known limitation: self-service by email.** berth names a person's namespace from a Kubernetes username that is an email. EKS cannot give a role
session such a username: a custom username that uses `{{SessionNameRaw}}` must have a colon before it (`prefix:jane@example.com`), and the
default username is an ARN. berth does not accept a prefixed username yet, so on EKS use listed `principals` for now, or add an identity provider
(OIDC) whose username claim is the email. See the CHANGELOG for when prefixed usernames are supported.

## Notes

- The chart owns `berth-system`. If the policy was applied by hand (`berth admin policy apply`), delete that namespace first: Helm will not adopt it.
- Self-service namespaces are not removed by Helm. Delete the namespace to offboard someone: the provisioner's cluster-scoped objects are owned by
  it and go with it. The person's home volume goes too.
- Removing a principal from `principals:` deletes their namespace, and with it their home PVC. Keep the entry, or back up first.
- `hack/test-chart.sh` checks the chart on a cluster: a restricted user can run a lease, and about two dozen bypass attempts are refused.
