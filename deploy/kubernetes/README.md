# Local Kubernetes material

This folder holds only local credential files created by [`scripts/bootstrap-local-secrets.py`](../../scripts/bootstrap-local-secrets.py). The `*.env.local` files are ignored by Git and by the Docker build context; do not publish them.

The portable manifests are in [`deploy/base`](../base), the PostgreSQL the root Kustomization applies by default in [`deploy/datastore`](../datastore), the optional observability in [`deploy/observability`](../observability) and the chart in [`deploy/helm/gateway`](../helm/gateway). See the [operations guide](https://m7gtw.com/docs/operate/operations/) to apply them to any Kubernetes cluster.

The administrator token is in `admin-token.env.local` here; `python3 scripts/console-sign-in.py --target kubernetes --url <console URL>` copies it to the clipboard without printing it. An installer of this repository never prints that token: it offers the copy instead ([contributor guide](../../AGENTS.md), "An installer never prints the first administrator's credential").
