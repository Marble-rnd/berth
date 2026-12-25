# berth, the shell variant

The first implementation of berth, in bash. The Go client in the repository root is the main one and behaves the same; this is kept for reference
and for places where a script is easier to read or audit. It uses the same cluster objects, labels and image contract, so both can manage the
same leases.

**It only supports images with berth baked in.** It does not know the overlay (policy `overlay:`, `berth up --sudo`): on a cluster whose policy turns the overlay on,
use the Go client.

It needs **bash 4 or newer** (macOS ships 3.2: `brew install bash`), and `kubectl`, `jq`, `yq` (the Go one, mikefarah/yq), `tar`, and the
`aws` CLI for credentials delegation. It runs on Linux and on macOS with the BSD tools; it checks for what it needs and says what is missing.

```console
$ export BERTH_CONTEXT=kind-berth BERTH_IMAGE=<image>
$ contrib/bash/berth up tiny
$ contrib/bash/berth shell
```

`berth help` lists the commands, which are the same as the Go client's. There is no automated test suite for it: it was checked by hand against the
same scenarios the Go end-to-end tests cover. Fixes go to the Go client first.
