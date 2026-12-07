output "url" {
  description = "The HTTPS address of the gateway."
  value       = "https://${local.address}"
}

output "next_steps" {
  description = "Where to sign in and how to check the deploy."
  value       = <<-EOT
    Console:  https://${local.address}/ui/   (sign in with ADMIN_TOKEN from tokens.env, beside ${var.platform_env_file})
    API:      https://${local.address}/v1    (Authorization: Bearer <CLIENT_TOKEN from the same file>)
    Check:    sh ../verify.sh https://${local.address} ${dirname(var.platform_env_file)}
  EOT
}

output "load_balancer_dns_name" {
  description = "With certificate_arn: the name to point your domain at (a CNAME or an alias record). Empty otherwise."
  value       = local.own_certificate ? aws_lb.gateway.dns_name : ""
}
