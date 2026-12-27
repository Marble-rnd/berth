# Architecture

berth is a client and a convention. There is no berth server: everything is a Kubernetes object that the client creates with the caller's own
credentials, so Kubernetes RBAC and admission are the access control.

## Objects

| Object | Where | Owner | What |
|---|---|---|---|
| Namespace `berth-<user>` | cluster | the principal | One per principal. Its label `berth/class` (set by an admin) picks the class; default `human`. |
| ResourceQuota `berth-limits` | principal namespace | the principal's namespace | Pods, CPU and memory limits, storage. Values come from the policy for the principal's class; refreshed on every `berth up`. |
| ConfigMap `berth-delegation` | principal namespace | the principal | What leases receive: AWS, env, files ([config](config.md)). |
| Secret `berth-secrets` | principal namespace | the principal | Values stored with `berth secret set`. |
| PVC `home` | principal namespace | the principal | Only with `--home`. One `--home` lease at a time. |
| ConfigMap `berth-policy` | namespace `berth-system` | an admin | Limits per class and tier ([policy](policy.md)). |
| Pod `<lease>` | principal namespace | – | The lease. Labels `berth/lease`, `berth/tier`, `berth/owner`, `berth/home`; annotation `berth/aws-profile`. |
| ConfigMap `docker-<lease>`, Secrets `creds-<lease>`, `env-<lease>`, `files-<lease>` | principal namespace | the pod | Per-lease; garbage-collected when the pod goes. |

## Who you are, and where your namespace comes from

The client asks the API server who it is (SelfSubjectReview). Two things follow from the answer:

- **The class** comes from the groups (see [policy](policy.md)).
- **The namespace name**, when the username is an email: `jane@example.com` is `berth-jane` (the text before the `@`, lower case, `.` and `_`
  as `-`, at most 56 characters). Any other username (an admin, a service account) keeps the name from `BERTH_USER` or the OS user. `BERTH_USER`
  still wins, but on a cluster with self-service the admission policy refuses a name that is not yours.

With the Helm chart's `selfService` enabled, nobody lists people. The first `berth up` creates `berth-<name>` with the annotation `berth/subject`
set to the username. Admission lets a member of the self-service group create exactly that namespace (the name, the `berth/owner` label and the
subject must all match the requester, and no class label may be set). The **provisioner** (`berth provisioner`, a Deployment from the chart) sees
the namespace, checks the name against the subject once more, and creates a RoleBinding for that one person, a role to read their namespace by name, and
a starting quota. The client waits for that (up to 30 s) the first time. The person then writes their own quota on every `berth up`, and admission
refuses a value above their class's quota. There is no server in the request path: if the provisioner is down, existing people keep working and
only new people wait.

## A lease

`berth up` does, in order: read the principal's class and the policy; refuse an image or a tier the class may not use, or a tier the image is not vetted for; apply the quota; free a persistent home
that nobody is using; resolve the limits (what you ask for, clamped to the maximum); resolve AWS credentials; collect environment variables and
files; create the per-lease objects; create the pod; make the pod the owner of those objects; wait until the Docker daemon in the pod answers.

The pod has an init container that prepares the home and the work directory and creates links to delivered files, and one main container whose
command is `/opt/berth/berth-init`. It is not privileged. It runs in a user namespace (`hostUsers: false`) with an unmasked `/proc`, seccomp and
AppArmor unconfined, and `/dev/net/tun`, which is what rootless Docker needs.

### Timers

- `idle`: seconds to wait for the first session.
- `grace`: seconds without any session before the pod ends.
- `ttl`: a hard limit. It is also set on the pod as `activeDeadlineSeconds` (ttl + 60), so Kubernetes ends the lease even if the init process is
  bypassed.

A *session* is a shell, an exec, a copy, or a running job. Each registers itself in `/tmp/berth-sessions` in the pod, and `berth-init` ends the
pod when none is alive for `grace` seconds. A job (`berth exec -d`, `berth run -d`) keeps the lease alive while it runs; `--keep` holds it afterwards so results can be fetched.

### Storage

| Path in the lease | Backing | Survives the lease |
|---|---|---|
| home | emptyDir, or the PVC `home` with `--home` | only with `--home` |
| work directory (`BERTH_WORKDIR`, default `/home/runner/work`) | emptyDir with a size limit | no |
| Docker's storage (`~/.local/share/docker`) | emptyDir | no |
| `/run/berth` (credentials, generated config) | memory | no |

Docker's storage is never on the home: overlay storage cannot live on NFS, and a persistent home must not keep a stale daemon state.

### Credentials

AWS credentials are resolved on the caller's machine in this order, and the first match wins: `--aws-profile`, `$AWS_PROFILE`, environment keys
with a session token, environment keys without one (refused unless `--allow-static`), the `default` profile. `$AWS_DEFAULT_PROFILE` is ignored. A
profile must yield an expiring session; one that does not is treated as long-lived static keys and refused. The credentials go into the Secret
`creds-<lease>` as a `credential_process` document; the lease's AWS config reads it, and `berth exec` (a shell) refreshes it every five minutes while open.
Environment variables you name in the config are read from your shell at `berth up`; files you name are copied read-only. None of it is written
into the home.

## The client

A single binary, built from `cmd/berth`:

- `internal/config`: the config and policy formats, resolution of limits, lint.
- `internal/awscred`: the credential order above.
- `internal/lease`: the objects of a lease (`spec.go`), `up`, sessions, copy, jobs, secrets, config and policy commands.
- `internal/kube`: client-go: connection (kubeconfig, or the service account when running in a pod), exec with exit codes, object helpers.
- `internal/tarx`: tar in Go, so copying does not depend on the local tar. Extraction refuses `..` paths and symlinks that leave the destination.
- `internal/cli`: the commands.

Scripts that run inside the lease (job control, the banner, copy extraction) are plain shell in the Go sources and in the image.
