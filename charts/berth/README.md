# berth Helm chart

The cluster side of berth. The berth client has no server: it creates objects with the caller's own credentials, so what this chart installs
(namespaces, RBAC, quotas, admission) is what actually enforces the policy.

```console
$ helm install berth charts/berth -n default -f my-values.yaml
```

Requires Kubernetes 1.30 or later (ValidatingAdmissionPolicy is GA there). The cluster must also run user-namespace pods; see the main README.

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

A person gets no rights on namespaces, quotas or labels, so they cannot raise their quota or change their class. The client notices that it
cannot write the quota and leaves the chart's quota alone.

## Admission

Applies to every pod created in a namespace labelled `berth/owner`. It refuses a pod that:

- does not run in a user namespace (`hostUsers: false`), or uses the host network, PID or IPC namespace;
- is privileged, or adds capabilities, or mounts a hostPath other than `/dev/net/tun`;
- claims a tier (label `berth/tier`) that its class may not use, or has container limits above that tier's `tiers:` size;
- has no `activeDeadlineSeconds`, or one above the class's `max_ttl` plus 60 seconds (the client adds the 60);
- uses an image outside `admission.allowedImagePrefixes` (when that is set).

The class limits follow the client's rules: `classes.C.tiers.T` over `classes.C` over `defaults.tiers.T` over `defaults`; a class the policy does not
list gets `defaults`; no `max_ttl` anywhere means 24h. The `tiers:` values must stay in step with the client's tiers (`internal/lease/spec.go`).

Trial it before enforcing: `admission.validationActions: [Warn]` (or `[Audit]`) reports violations without refusing anything.

Pod Security Admission cannot do this job: the lease pod runs with an unmasked `/proc` and unconfined seccomp, so it fails PSA's baseline level.
These policies are the guard instead.

## Values

See [values.yaml](values.yaml). `principals[].subjects` take Kubernetes `User`, `Group` or `ServiceAccount` subjects; on EKS, map IAM identities to
users or groups with access entries. `policy:` is the document `berth policy apply` takes ([docs/policy.md](../../docs/policy.md)); durations are
seconds or `30s` / `5m` / `8h`.

## Notes

- The chart owns `berth-system`. If the policy was applied by hand (`berth policy apply`), delete that namespace first: Helm will not adopt it.
- Removing a principal from `principals:` deletes their namespace, and with it their home PVC. Keep the entry, or back up first.
- `hack/test-chart.sh` checks the chart on a cluster: a restricted user can run a lease, and about two dozen bypass attempts are refused.
