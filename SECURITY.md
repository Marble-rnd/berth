# Security policy

## Reporting a vulnerability

Please **do not open a public issue** for a security problem. Use GitHub's private vulnerability reporting on this repository (Security tab,
"Report a vulnerability"). Include what you found, how to reproduce it, and what it lets an attacker do.

We will acknowledge a report as soon as we can, work with you on a fix, and credit you in the release notes if you want. Please give us a
reasonable time to fix a problem before you disclose it.

## Supported versions

berth is pre-1.0. Only the latest release receives fixes.

## What is in scope

- The client: how it handles credentials (delivery to a lease, never into the home), what it writes to disk, how it unpacks archives from a lease
  (`internal/tarx` refuses path traversal and symlinks that leave the destination), and how it picks AWS credentials.
- The pod it creates: whether it can be made to run privileged, or to expose more of the node than documented.
- The reference image and its scripts.

## Known limits, by design

- The client cannot enforce limits against someone who bypasses it. Quotas, namespace labels and the policy need RBAC and admission policies
  on the cluster ([docs/policy.md](docs/policy.md)); shipping them is on the roadmap.
- The pods are less hardened than usual: they need an unmasked `/proc`, seccomp and AppArmor unconfined, and `/dev/net/tun`, in a user namespace.
  Run them on a dedicated node pool and do not give leases access to anything you would not give a person with a shell on that node.
- Credentials delivered to a lease are readable by anyone who can read the namespace's Secrets or exec into the pod.
