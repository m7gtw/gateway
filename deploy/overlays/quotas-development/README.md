# Kubernetes development profile with quotas

[Operations](https://m7gtw.com/docs/operate/operations/) · [Budgets](https://m7gtw.com/docs/features/budgets-and-tpm/) · [Deploy modes](https://m7gtw.com/docs/operate/deployment-modes/)

The profile is rendered from the portable base, with nine quota flags explicitly enabled. The renderer copies only known public entries to temporary staging and lets Kustomize compute the ConfigMap names and references. It does not copy local credentials or change the base file. It accepts regular files of up to 1 MiB and a total of 4 MiB; before running, it refuses symlinks on files/directories, FIFOs, remote references, unexpected generators and a divergent Kustomization structure. Flags must be declared once and turned off. The command accepts only `--check`, with no Kubernetes connection parameters. This avoids a second, divergent full configuration. `--check` renders without printing; it does not access the cluster API.

```sh
python3 scripts/render-quota-development.py > /tmp/gateway-quota-development.yaml
# Review the Kubernetes context, namespace, image, resources and Secret references.
kubectl apply --server-side --field-manager=m7gtw -f /tmp/gateway-quota-development.yaml
kubectl -n m7gtw rollout status deployment/m7gtw --timeout=180s
```

The apply must be server-side: the full OpenAPI exceeds 256 KiB, the limit of the `last-applied-configuration` annotation used by client-side apply, but it fits in the ConfigMap of up to 1 MiB. Do not truncate the contract or use `--force-conflicts` automatically; review ownership if there is a conflict. Helm has its own release manager.

The image must be available to the nodes, and the Secret/PostgreSQL must exist. The render uses the same binary, API and behavior configuration as the other deploy modes; it does not depend on a specific local distribution. In Helm, the equivalent is to supply `gateway.config` with these flags and run an upgrade with `--atomic --wait`.

Enabling flags does not create policies, keys or rates, nor does it protect subjects without an applicable policy. Prepare them through the console/API with authorization and review. Drain old replicas before announcing enforcement. The validation environment can use a dedicated team and development caps; the business limits of real teams remain an explicit operator decision.

To turn off new protected admissions, restore the previous declarative base with a compatible image/configuration and follow the rollout. Preserve the database, counters, proofs and unknown reservations. Turning off flags does not release held balance. The gate checks that only the expected flags change and that symbolic entries or divergent configuration are refused.
