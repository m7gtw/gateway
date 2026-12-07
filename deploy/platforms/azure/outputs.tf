output "url" {
  description = "The HTTPS address of the gateway."
  value       = "https://${azurerm_container_app.gateway.ingress[0].fqdn}"
}

output "next_steps" {
  description = "Where to sign in and how to check the deploy."
  value       = <<-EOT
    Console:  https://${azurerm_container_app.gateway.ingress[0].fqdn}/ui/   (sign in with ADMIN_TOKEN from tokens.env, beside ${var.platform_env_file})
    API:      https://${azurerm_container_app.gateway.ingress[0].fqdn}/v1    (Authorization: Bearer <CLIENT_TOKEN from the same file>)
    Check:    sh ../verify.sh https://${azurerm_container_app.gateway.ingress[0].fqdn} ${dirname(var.platform_env_file)}
  EOT
}
