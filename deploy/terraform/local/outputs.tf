locals {
  # The printed kubectl commands name the same cluster Terraform used: always
  # the kubeconfig file (kubectl would follow KUBECONFIG, Terraform does not),
  # and the context when set. A value with any character outside a plain
  # path is single-quoted for the shell.
  quote                = { for k, v in { kubeconfig = local.kubeconfig_path, context = var.kube_context } : k => length(regexall("[^A-Za-z0-9_./:@=+-]", v)) > 0 ? "'${replace(v, "'", "'\\''")}'" : v }
  context_flag         = " --kubeconfig ${local.quote.kubeconfig}${var.kube_context == "" ? "" : " --context ${local.quote.context}"}"
  port_forward_command = "kubectl${local.context_flag} -n ${local.namespace} port-forward svc/${local.service_name} ${var.local_port}:${var.service_port}"

  # Terraform runs provisioners without a terminal, so apply cannot offer to
  # copy the token itself. This line does it afterwards: the token goes from
  # terraform output to the first clipboard tool found on its standard input,
  # never to the screen, an argument or a log.
  admin_token_copy_command = "terraform output -raw admin_token | sh -c 'IFS= read -r v; [ -n \"$v\" ] || { echo \"no token read\" >&2; exit 1; }; [ -z \"$SSH_CONNECTION$SSH_TTY\" ] || { echo \"over SSH the clipboard would be the remote one: read the token instead\" >&2; exit 1; }; for t in pbcopy wl-copy xclip xsel clip.exe; do case $t in wl-copy) [ -n \"$WAYLAND_DISPLAY\" ] || { t=; continue; };; xclip|xsel) [ -n \"$DISPLAY\" ] || { t=; continue; };; esac; command -v $t >/dev/null 2>&1 && break; t=; done; case $t in xclip) set -- -selection clipboard;; xsel) set -- --clipboard --input;; \"\") echo \"no clipboard tool: pbcopy, wl-copy, xclip, xsel or clip.exe\" >&2; exit 1;; *) set --;; esac; printf %s \"$v\" | $t \"$@\"'"

  # Step 1 of next_steps: how the URLs below come to answer, per var.expose.
  reach = {
    "port-forward" = <<-EOT
      The gateway answers at ${local.base_url}: apply started a kubectl port-forward
         in the background and keeps it running (log: .port-forward/log in this folder).
         If it stops, after a reboot for example, run terraform apply again: it sees
         that the forward is gone and starts it. To stop it, terraform destroy, or
         terraform apply -var expose=none.
    EOT
    nodeport       = <<-EOT
      The gateway is the NodePort Service ${local.exposed_service} on port ${var.node_port}
         (cluster: ${coalesce(local.local_cluster, "-")}). ${local.external_step}
    EOT
    loadbalancer   = <<-EOT
      The gateway is the LoadBalancer Service ${local.exposed_service} on port ${var.load_balancer_port}
         (cluster: ${coalesce(local.local_cluster, "-")}). ${local.external_step}
    EOT
    none           = <<-EOT
      Nothing reaches the gateway from this machine yet (expose = none). In another
         terminal, keep this running:
           ${local.port_forward_command}
    EOT
  }
}

output "namespace" {
  description = "Namespace of the gateway."
  value       = local.namespace
}

output "expose" {
  description = "How this machine reaches the gateway: port-forward, nodeport, loadbalancer or none."
  value       = var.expose
}

output "local_cluster" {
  description = "With expose nodeport or loadbalancer: the kind of local cluster the first node shows (k3d, k3s, minikube, kind, docker-desktop, orbstack or other), which decides the address in the URLs. null otherwise."
  value       = local.local_cluster
}

output "port_forward_command" {
  description = "The kubectl port-forward to the gateway Service, to run by hand: with expose = none, on Windows, or to reach it from another port."
  value       = local.port_forward_command
}

output "console_url" {
  description = "The console. With expose = port-forward it answers as soon as apply ends; with nodeport or loadbalancer, after the step next_steps gives for your cluster; with none, after port_forward_command runs."
  value       = "${local.base_url}/ui/"
}

output "api_base_url" {
  description = "OpenAI-compatible base URL for clients; it answers when console_url does."
  value       = "${local.base_url}/v1"
}

output "admin_token" {
  description = "The console administrator's sign-in. Read it with: terraform output -raw admin_token"
  value       = local.admin_token
  sensitive   = true
}

output "viewer_token" {
  description = "A read-only console sign-in, accepted only with features.admin_viewer: true (off by default). Read it with: terraform output -raw viewer_token"
  value       = local.viewer_token
  sensitive   = true
}

output "client_token" {
  description = "A client key for the model chat-default (team platform). Read it with: terraform output -raw client_token"
  value       = local.client_token
  sensitive   = true
}

output "admin_token_copy_command" {
  description = "Copies the console administrator's token to the clipboard without printing it (pbcopy, wl-copy, xclip, xsel or clip.exe). Run it in this folder."
  value       = local.admin_token_copy_command
}

output "next_steps" {
  description = "What to do after the install."
  value       = <<-EOT
    1. ${trimspace(local.reach[var.expose])}
    2. Copy the administrator token to the clipboard, without printing it:
         ${local.admin_token_copy_command}
       then open ${local.base_url}/ui/ and paste it. Over SSH or without a
       clipboard tool, the token is the sensitive output admin_token.
    3. Make a first call:
         curl ${local.base_url}/v1/chat/completions \
           -H "Authorization: Bearer $(terraform output -raw client_token)" \
           -H "Content-Type: application/json" \
           -d '{"model":"chat-default","messages":[{"role":"user","content":"Hello!"}]}'
  EOT
}
