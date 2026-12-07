output "url" {
  description = "The HTTPS address of the gateway."
  value       = google_cloud_run_v2_service.gateway.uri
}

output "next_steps" {
  description = "Where to sign in and how to check the deploy."
  value       = <<-EOT
    Console:  ${google_cloud_run_v2_service.gateway.uri}/ui/   (sign in with ADMIN_TOKEN from tokens.env, beside ${var.platform_env_file})
    API:      ${google_cloud_run_v2_service.gateway.uri}/v1    (Authorization: Bearer <CLIENT_TOKEN from the same file>)
    Check:    sh ../verify.sh ${google_cloud_run_v2_service.gateway.uri} ${dirname(var.platform_env_file)}
  EOT
}
