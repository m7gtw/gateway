# How the gateway is reached from this machine (var.expose):
#
#   port-forward  the default: a `kubectl port-forward` that port-forward.sh
#                 starts in the background and keeps running, so console_url
#                 and api_base_url answer when apply ends. The same on every
#                 local cluster; macOS and Linux only.
#   nodeport      a NodePort Service on var.node_port; each kind of cluster
#                 needs its own step to reach a node port (next_steps says it)
#   loadbalancer  a LoadBalancer Service on var.load_balancer_port, for the
#                 clusters that answer one (k3s and k3d ServiceLB, Docker
#                 Desktop, OrbStack, minikube with `minikube tunnel`)
#   none          nothing: run the port_forward_command output yourself

locals {
  forward        = var.expose == "port-forward"
  external       = contains(["nodeport", "loadbalancer"], var.expose)
  forward_dir    = "${abspath(path.module)}/.port-forward"
  forward_script = "${abspath(path.module)}/port-forward.sh"
}

# -- port-forward

# Read at every plan: the token of this folder's running forward, or a new
# one when none runs and answers (the first apply, after a reboot, after it
# was killed), and the kubeconfig context.
# A new token replaces terraform_data.port_forward below, which starts the
# forward again; a running forward keeps its token, so a plan shows no change.
data "external" "port_forward" {
  count   = local.forward ? 1 : 0
  program = ["sh", local.forward_script, "status", local.forward_dir, tostring(var.local_port), local.kubeconfig_path, "ctx:${var.kube_context}"]

  lifecycle {
    # A Windows path (C:/...): there is no POSIX shell to keep the forward.
    precondition {
      condition     = !can(regex("^[A-Za-z]:", abspath(path.module)))
      error_message = "The managed port-forward needs a POSIX shell (macOS or Linux). On Windows, set expose = \"none\" and run, in a terminal of its own, the command that terraform output -raw port_forward_command prints."
    }
  }
}

locals {
  # What the forward runs with; the keys become the PF_* variables of
  # port-forward.sh. A change to any of them but the timeout restarts it.
  forward_settings = local.forward ? {
    token      = data.external.port_forward[0].result.token
    script     = local.forward_script
    dir        = local.forward_dir
    kubeconfig = local.kubeconfig_path
    # Pinned: an empty kube_context follows the kubeconfig's current context
    # at each plan, as the providers do, so switching it restarts the forward
    # against the cluster the next apply installs into.
    context      = var.kube_context != "" ? var.kube_context : data.external.port_forward[0].result.context
    namespace    = local.namespace
    service      = local.service_name
    local_port   = tostring(var.local_port)
    service_port = tostring(var.service_port)
    timeout      = tostring(var.port_forward_timeout_seconds)
  } : null
}

resource "terraform_data" "port_forward" {
  count            = local.forward ? 1 : 0
  triggers_replace = local.forward ? { for k, v in local.forward_settings : k => v if k != "timeout" } : null
  input            = local.forward_settings

  # Starts the forward and waits until /health/ready answers through it, so
  # apply ends with working URLs; fails naming the port when it is taken.
  provisioner "local-exec" {
    interpreter = ["/bin/sh", "-c"]
    command     = "exec sh \"$PF_SCRIPT\" start"
    environment = { for k, v in self.input : "PF_${upper(k)}" => v }
  }

  # On destroy, and before a replacement starts a new one.
  provisioner "local-exec" {
    when        = destroy
    interpreter = ["/bin/sh", "-c"]
    command     = "if [ -f \"$PF_SCRIPT\" ]; then sh \"$PF_SCRIPT\" stop; else echo \"m7gtw port-forward: $PF_SCRIPT is missing, nothing stopped\"; fi"
    environment = { for k, v in self.input : "PF_${upper(k)}" => v }
  }

  depends_on = [helm_release.gateway]
}

# -- nodeport and loadbalancer

# The first node tells which local cluster this is, and so which address
# reaches it and which extra step it needs.
data "kubernetes_nodes" "cluster" {
  count = local.external ? 1 : 0
}

locals {
  node        = local.external ? data.kubernetes_nodes.cluster[0].nodes[0] : null
  node_name   = try(local.node.metadata[0].name, "")
  node_labels = try(local.node.metadata[0].labels, {})
  kubelet     = try(local.node.status[0].node_info[0].kubelet_version, "")
  provider_id = try(local.node.spec[0].provider_id, "")
  node_ip     = try([for a in local.node.status[0].addresses : a.address if a.type == "InternalIP"][0], "")
  # minikube labels its nodes with the profile name (minikube -p).
  minikube_profile = lookup(local.node_labels, "minikube.k8s.io/name", "minikube")

  local_cluster = !local.external ? null : (
    startswith(local.node_name, "k3d-") ? "k3d" :
    strcontains(local.kubelet, "+k3s") ? "k3s" :
    contains(keys(local.node_labels), "minikube.k8s.io/name") ? "minikube" :
    local.node_name == "docker-desktop" ? "docker-desktop" :
    local.node_name == "orbstack" ? "orbstack" :
    startswith(local.provider_id, "kind://") ? "kind" : "other"
  )

  exposed_service = "${local.service_name}-${var.expose}"

  # The address that reaches the Service from this machine, per cluster.
  external_host = !local.external ? null : lookup(var.expose == "nodeport" ? tomap({
    k3d              = "localhost"
    kind             = "localhost"
    "docker-desktop" = "localhost"
    orbstack         = "localhost"
    }) : tomap({
    k3d              = "localhost"
    k3s              = local.node_ip
    "docker-desktop" = "localhost"
    orbstack         = "localhost"
  }), local.local_cluster, var.expose == "nodeport" ? local.node_ip : "<EXTERNAL-IP>")

  # The step each cluster needs before that address answers.
  external_step = !local.external ? "" : lookup(var.expose == "nodeport" ? tomap({
    k3d              = "k3d forwards a node port only when the cluster was created with it: k3d cluster create <name> -p \"${var.node_port}:${var.node_port}@server:0\". Without it, recreate the cluster that way, or use expose = \"port-forward\"."
    kind             = "kind forwards a node port only when the cluster config maps it: under the control-plane node, extraPortMappings: [{containerPort: ${var.node_port}, hostPort: ${var.node_port}}], given to kind create cluster --config. Without it, recreate the cluster that way, or use expose = \"port-forward\"."
    minikube         = "The URL uses the node address (minikube ip). With the docker driver on macOS or Windows that address is not reachable: run minikube service ${local.exposed_service} -n ${local.namespace} --url -p ${local.minikube_profile} in a terminal of its own, keep it running, and use the URL it prints."
    k3s              = "The URL uses the node address; on the node itself, http://localhost:${var.node_port} works too."
    "docker-desktop" = "Docker Desktop answers node ports on localhost."
    orbstack         = "OrbStack answers node ports on localhost."
    }) : tomap({
    k3d              = "k3d reaches ServiceLB through its load balancer only when the cluster was created with the port: k3d cluster create <name> -p \"${var.load_balancer_port}:${var.load_balancer_port}@loadbalancer\". Without it, recreate the cluster that way, or use expose = \"port-forward\"."
    k3s              = "ServiceLB, built into k3s, answers on the address of every node."
    minikube         = "Run minikube tunnel -p ${local.minikube_profile} in a terminal of its own and keep it open; then kubectl${local.context_flag} -n ${local.namespace} get svc ${local.exposed_service} shows the EXTERNAL-IP to use in the URLs (127.0.0.1 with the docker driver on macOS)."
    kind             = "kind has no load balancer of its own: run cloud-provider-kind (https://github.com/kubernetes-sigs/cloud-provider-kind), then kubectl${local.context_flag} -n ${local.namespace} get svc ${local.exposed_service} shows the EXTERNAL-IP to use in the URLs."
    "docker-desktop" = "Docker Desktop answers LoadBalancer Services on localhost."
    orbstack         = "OrbStack answers LoadBalancer Services on localhost."
    }), local.local_cluster, var.expose == "nodeport" ?
    "The URL uses the first node's InternalIP, which must be reachable from this machine." :
  "Your cluster's load balancer assigns the address: kubectl${local.context_flag} -n ${local.namespace} get svc ${local.exposed_service} shows it as EXTERNAL-IP.")
}

# The module's own Service, so the node port is the fixed var.node_port that
# a k3d or kind port mapping can name before the install. It selects the
# gateway Pods like the chart's Service does.
resource "kubernetes_service_v1" "exposed" {
  count = local.external ? 1 : 0
  metadata {
    name      = local.exposed_service
    namespace = local.namespace
    labels    = { "app.kubernetes.io/part-of" = "m7gtw" }
  }
  spec {
    type = var.expose == "nodeport" ? "NodePort" : "LoadBalancer"
    selector = {
      "app.kubernetes.io/name"     = "gateway"
      "app.kubernetes.io/instance" = var.release_name
    }
    port {
      name        = "http"
      port        = var.expose == "nodeport" ? var.service_port : var.load_balancer_port
      target_port = "http"
      node_port   = var.expose == "nodeport" ? var.node_port : null
    }
  }
  # A cluster without a load balancer (minikube before minikube tunnel, kind)
  # would hold apply until it timed out.
  wait_for_load_balancer = false
  depends_on             = [helm_release.gateway]
}

locals {
  base_url = (
    local.forward || var.expose == "none" ? "http://localhost:${var.local_port}" :
    var.expose == "nodeport" ? "http://${local.external_host}:${var.node_port}" :
    "http://${local.external_host}:${var.load_balancer_port}"
  )
}
