# m7gtw on a local Kubernetes with Terraform

This folder installs m7gtw on the Kubernetes cluster of your current kubeconfig context (minikube, k3s, k3d, kind, Docker Desktop, OrbStack) with one command, and ends with the console URL already answering. It generates the console tokens, a client key and the database password, writes them into the Secret the Helm chart reads, installs the chart with its bundled PostgreSQL and every shipped default, and starts a `kubectl port-forward` that it keeps running.

You need Terraform 1.5 or later, kubectl, curl, `ps` and a running local cluster, on macOS or Linux. Helm itself is not needed: Terraform installs the chart. On Windows, set `expose = "none"` and run the port-forward yourself (see [Reach the gateway](#reach-the-gateway)).

## Install

```bash
export TF_VAR_openai_api_key=sk-...   # optional: without it everything but the call to OpenAI works
terraform init
terraform apply
```

`apply` shows the plan, asks for `yes`, waits until every Pod is ready, then starts the port-forward and waits until the gateway answers through it. It ends with `Apply complete! Resources: 11 added` (a few minutes the first time: the cluster pulls the images and the gateway creates its database schema). Then:

```bash
terraform output next_steps
```

prints where the gateway answers (`http://localhost:8080/ui/` for the console, `http://localhost:8080/v1` for clients), the line that copies the administrator token to the clipboard, and a first call with `terraform output -raw client_token`. The tokens are sensitive outputs: the plan and `apply` never print them.

### Sign in without printing the token

```bash
eval "$(terraform output -raw admin_token_copy_command)"
```

copies the administrator token to the clipboard: `terraform output -raw admin_token` goes straight to the input of the first clipboard tool found (`pbcopy`, `wl-copy`, `xclip`, `xsel` or `clip.exe`), so the token never shows on the screen, in the process list or in a log. Then open the console and paste it. Terraform runs its provisioners without a terminal, so `apply` cannot ask whether to copy it; this line does it afterwards. Over SSH, without a clipboard tool, or when the output is empty, the line copies nothing and says why; the token is then the sensitive output `admin_token`. On Windows PowerShell: `terraform output -raw admin_token | Set-Clipboard`.

The installers of m7gtw that generate the first administrator's token end this way: it is never printed, and is offered for the clipboard next to the console's address ([first sign-in](https://m7gtw.com/docs/features/console/#first-sign-in)).

To add or change the OpenAI key later, set `TF_VAR_openai_api_key`, run `terraform apply` again, then `kubectl -n m7gtw rollout restart deployment/gateway-gateway` (with the `--kubeconfig`, and the `--context` when you set one, of `terraform output -raw port_forward_command`): the gateway reads the Secret when it starts. The port-forward reconnects to the new Pod by itself.

## Reach the gateway

The `expose` variable chooses how this machine reaches the gateway. The default works the same on every local cluster.

| `expose` | What `apply` does | The URLs |
| --- | --- | --- |
| `port-forward` (default) | Starts `kubectl port-forward` on `local_port` in the background and waits until `/health/ready` answers through it | `http://localhost:8080`, answering when `apply` ends |
| `nodeport` | Creates the Service `gateway-gateway-nodeport` on node port `node_port` (30080) | Per cluster, after one extra step; `next_steps` gives it |
| `loadbalancer` | Creates the Service `gateway-gateway-loadbalancer` on port `load_balancer_port` (8080) | Per cluster, after one extra step; `next_steps` gives it |
| `none` | Nothing | In a terminal of its own, run the command `terraform output -raw port_forward_command` prints |

The extra step of each cluster, which the module detects from the first node (the `local_cluster` output):

| Cluster | `nodeport` | `loadbalancer` |
| --- | --- | --- |
| k3d | Create the cluster with `-p "30080:30080@server:0"`; then `http://localhost:30080` | Create the cluster with `-p "8080:8080@loadbalancer"`; then `http://localhost:8080` |
| kind | Create the cluster with `extraPortMappings` `containerPort: 30080, hostPort: 30080`; then `http://localhost:30080` | Run [cloud-provider-kind](https://github.com/kubernetes-sigs/cloud-provider-kind), then use the Service's `EXTERNAL-IP` |
| minikube | `http://<minikube ip>:30080`; with the docker driver on macOS or Windows, `minikube service gateway-gateway-nodeport -n m7gtw --url` instead | Keep `minikube tunnel` running, then use the Service's `EXTERNAL-IP` |
| k3s | `http://<node address>:30080` | `http://<node address>:8080` (ServiceLB) |
| Docker Desktop, OrbStack | `http://localhost:30080` | `http://localhost:8080` |

Change mode with `terraform apply -var expose=nodeport` (or set it in `terraform.tfvars`); the old mode's forward or Service is removed.

### How the port-forward is kept running

`port-forward.sh` runs `kubectl port-forward` in a loop that starts it again whenever it exits, which happens each time the gateway Pod is replaced. It keeps its PID files and its log in `.port-forward/` in this folder (ignored by Git), and it stops within about 20 seconds when that folder is deleted. Before stopping a PID it checks the process command line, so a stale PID file never stops another program. It keeps the kubeconfig context it started with: with `kube_context` empty, switching `kubectl config use-context` makes the next apply install into the new context and restart the forward there, never in between.

At every plan, Terraform asks the script whether the forward still runs and answers. When it does not (after a reboot, or after it was killed), the plan replaces `terraform_data.port_forward`, and the apply starts the forward again. So, to bring it back, run:

```bash
terraform apply
```

To restart it on purpose: `terraform apply -replace='terraform_data.port_forward[0]'`. `terraform destroy` stops it and frees the port.

## What it creates

- the namespace `m7gtw`;
- the Secret `gateway-secrets`: the SHA-256 of the administrator, read-only and client tokens, the console session key, the provider encryption key, the database password and URL, the analytics store password (used only if you turn the analytics store on) and `OPENAI_API_KEY`;
- the Helm release `gateway` of the chart `oci://ghcr.io/m7gtw/charts/gateway`: the gateway (`deployment/gateway-gateway`, `service/gateway-gateway`), and its PostgreSQL with a 2 GiB volume; the chart's example OpenTelemetry Collector only with `-var collector=true` (the gateway sends to it only with the `otlp_*` flags on);
- with `expose = "port-forward"`, the local forward (`terraform_data.port_forward`); with `nodeport` or `loadbalancer`, the Service `gateway-gateway-<expose>`.

The Terraform state (`terraform.tfstate`, in this folder) holds the tokens and passwords: keep it private, like the tokens themselves.

## Variables

Every variable has a default; set one with `-var name=value`, a `terraform.tfvars` file or `TF_VAR_name`.

| Variable | Default | What it is for |
| --- | --- | --- |
| `kubeconfig_path` | `~/.kube/config` | One kubeconfig file. Terraform does not read `KUBECONFIG`: pass its file here |
| `kube_context` | `""` (the current context) | The context to install into |
| `namespace` | `m7gtw` | Namespace of everything above |
| `create_namespace` | `true` | `false` uses an existing namespace; the database volume then stays after `destroy` |
| `release_name` | `gateway` | Helm release name; the gateway Deployment and Service are named `<release_name>-gateway` |
| `image_repository` | `ghcr.io/m7gtw/gateway` | Gateway image |
| `image_tag` | `0.1.9` | Image tag, the release version |
| `image_digest` | `""` | `sha256:...`; takes precedence over the tag |
| `chart_repository` | `oci://ghcr.io/m7gtw/charts` | Chart repository; `""` makes `chart` a local path |
| `chart` | `gateway` | Chart name, or a local chart path |
| `chart_version` | `0.1.9` | Chart version (ignored for a local path) |
| `secret_name` | `gateway-secrets` | The Secret this module writes |
| `openai_api_key` | `""` (a placeholder) | Sensitive; set it through `TF_VAR_openai_api_key` |
| `expose` | `port-forward` | `port-forward`, `nodeport`, `loadbalancer` or `none` (see above) |
| `local_port` | `8080` | Port on this machine of the port-forward |
| `port_forward_timeout_seconds` | `60` | How long `apply` waits for the gateway to answer through the forward |
| `node_port` | `30080` | Node port with `expose = "nodeport"`, 30000 to 32767 |
| `load_balancer_port` | `8080` | Service port with `expose = "loadbalancer"` |
| `service_port` | `8080` | Port of the gateway Service inside the cluster |
| `helm_timeout_seconds` | `600` | How long the install waits for the Pods |
| `extra_values` | `[]` | More chart values as YAML documents, such as `[file("my-values.yaml")]`, applied after the module's own; leave `nameOverride`, `fullnameOverride` and the `database.bundled` names alone |

The gateway's own settings and feature flags are those of the chart's bundled configuration; change them in the console, or pass your own YAML with `extra_values` (`gateway: {config: ...}`). The other [Helm values](https://m7gtw.com/docs/operate/operations/#installing-with-helm) work through `extra_values`; the module sets `image.*`, `gateway.existingSecret` and `service.type`/`service.port` itself.

## Build your own image

The defaults pull the image and the chart that each release publishes to `ghcr.io/m7gtw`. To run a build of your own instead (an unreleased change, or a cluster that cannot reach the registry), build the image from a checkout of the source, load it, and point the variables at it and at the checkout's chart folder:

```bash
scripts/build-image.sh gateway:local                 # from the checkout's root
k3d image import gateway:local -c <cluster>          # or: minikube image load gateway:local / kind load docker-image gateway:local
terraform apply -var image_repository=gateway -var image_tag=local \
  -var chart_repository= -var chart=<checkout>/deploy/helm/gateway
```

With OrbStack or the kubeadm cluster of Docker Desktop the cluster already sees the images Docker builds, so skip the import.

## Remove everything

```bash
terraform destroy
```

It stops the port-forward, uninstalls the release and deletes the Secret and the namespace, and with it the database volume and its data.

The [Quickstart](https://m7gtw.com/docs/start/quickstart/#local-kubernetes-with-terraform) walks through the same steps, with the expected result of each and the [common failures](https://m7gtw.com/docs/start/quickstart/#common-failures).
