# m7gtw on AWS: an ECS service on Fargate from the published image, an RDS
# for PostgreSQL instance in a private network of its own, and an HTTPS
# address from CloudFront. The secrets are SecureString parameters of Systems
# Manager Parameter Store.

locals {
  # platform.env is KEY=VALUE lines written by generate-secrets.sh.
  platform_env = {
    for line in split("\n", file(var.platform_env_file)) :
    split("=", line)[0] => trimspace(join("=", slice(split("=", line), 1, length(split("=", line)))))
    if length(regexall("^[A-Z0-9_]+=", line)) > 0
  }
  from_platform_env = [
    "GATEWAY_UI_SESSION_KEY",
    "GATEWAY_PROVIDER_ENCRYPTION_KEY",
    "GATEWAY_UI_ADMIN_SHA256",
    "GATEWAY_CLIENT_KEY_SHA256",
  ]
  # RDS for PostgreSQL 16 refuses connections without TLS.
  database_url = "postgres://${aws_db_instance.gateway.username}:${random_password.database.result}@${aws_db_instance.gateway.address}:${aws_db_instance.gateway.port}/${aws_db_instance.gateway.db_name}?sslmode=require"
  secrets = merge(
    { for key in local.from_platform_env : key => local.platform_env[key] },
    {
      GATEWAY_DATABASE_URL = local.database_url
      OPENAI_API_KEY       = var.openai_api_key
    },
  )
  secret_names = toset(concat(local.from_platform_env, ["GATEWAY_DATABASE_URL", "OPENAI_API_KEY"]))
  # With your own certificate the load balancer is public and serves HTTPS
  # itself; without one it stays internal, behind CloudFront.
  own_certificate = var.certificate_arn != ""
  # The side that closes an idle connection must be the one in front: the
  # gateway keeps idle connections 30 s longer than the load balancer and
  # than CloudFront's 60 s keep-alive. Otherwise the gateway closes a pooled
  # connection the balancer then reuses, and the client gets a 502.
  gateway_idle_timeout_seconds = max(var.idle_timeout_seconds, 60) + 30
  address = local.own_certificate ? (
    var.domain != "" ? var.domain : aws_lb.gateway.dns_name
  ) : aws_cloudfront_distribution.gateway[0].domain_name
  zones = slice(data.aws_availability_zones.available.names, 0, 2)
}

data "aws_availability_zones" "available" {
  state = "available"
}

data "aws_caller_identity" "current" {}

# --- Network: the gateway runs in public subnets, so it reaches the model
# providers and pulls its image without a NAT gateway. The database and the
# load balancer are in private subnets, with no route to the internet.

resource "aws_vpc" "gateway" {
  cidr_block           = "10.43.0.0/16"
  enable_dns_support   = true
  enable_dns_hostnames = true
  tags                 = { Name = var.name }
}

resource "aws_internet_gateway" "gateway" {
  vpc_id = aws_vpc.gateway.id
  tags   = { Name = var.name }
}

resource "aws_subnet" "public" {
  count             = 2
  vpc_id            = aws_vpc.gateway.id
  cidr_block        = "10.43.${count.index}.0/24"
  availability_zone = local.zones[count.index]
  tags              = { Name = "${var.name}-public-${count.index + 1}" }
}

# RDS and the load balancer each need subnets in two zones.
resource "aws_subnet" "private" {
  count             = 2
  vpc_id            = aws_vpc.gateway.id
  cidr_block        = "10.43.${count.index + 10}.0/24"
  availability_zone = local.zones[count.index]
  tags              = { Name = "${var.name}-private-${count.index + 1}" }
}

resource "aws_route_table" "public" {
  vpc_id = aws_vpc.gateway.id
  route {
    cidr_block = "0.0.0.0/0"
    gateway_id = aws_internet_gateway.gateway.id
  }
  tags = { Name = "${var.name}-public" }
}

resource "aws_route_table_association" "public" {
  count          = 2
  subnet_id      = aws_subnet.public[count.index].id
  route_table_id = aws_route_table.public.id
}

# CloudFront's origin-facing addresses. Its private connection into the
# network keeps them as the source of each request, so a rule that allows the
# network's own range lets nothing in.
data "aws_ec2_managed_prefix_list" "cloudfront" {
  name = "com.amazonaws.global.cloudfront.origin-facing"
}

# Without a certificate of your own the load balancer is internal, with no
# public address: only CloudFront's private connection reaches it. With one
# it is public: HTTPS from anywhere, and HTTP only to be redirected.
resource "aws_security_group" "balancer" {
  name        = "${var.name}-balancer"
  description = "In to the m7gtw load balancer"
  vpc_id      = aws_vpc.gateway.id
  dynamic "ingress" {
    for_each = local.own_certificate ? [] : [80]
    content {
      description     = "HTTP from CloudFront"
      from_port       = 80
      to_port         = 80
      protocol        = "tcp"
      prefix_list_ids = [data.aws_ec2_managed_prefix_list.cloudfront.id]
    }
  }
  dynamic "ingress" {
    for_each = local.own_certificate ? [443, 80] : []
    content {
      description = ingress.value == 443 ? "HTTPS from anywhere" : "HTTP from anywhere, redirected to HTTPS"
      from_port   = ingress.value
      to_port     = ingress.value
      protocol    = "tcp"
      cidr_blocks = ["0.0.0.0/0"]
    }
  }
  egress {
    description = "To the gateway"
    from_port   = 8080
    to_port     = 8080
    protocol    = "tcp"
    cidr_blocks = [aws_vpc.gateway.cidr_block]
  }
}

# The gateway has a public address for its outbound calls, and accepts
# connections from the load balancer only.
resource "aws_security_group" "gateway" {
  name        = "${var.name}-gateway"
  description = "The m7gtw gateway: in from the load balancer, out to anywhere"
  vpc_id      = aws_vpc.gateway.id
  ingress {
    description     = "The gateway port from the load balancer"
    from_port       = 8080
    to_port         = 8080
    protocol        = "tcp"
    security_groups = [aws_security_group.balancer.id]
  }
  egress {
    description = "The database, the image registry and the model providers"
    from_port   = 0
    to_port     = 0
    protocol    = "-1"
    cidr_blocks = ["0.0.0.0/0"]
  }
}

resource "aws_security_group" "database" {
  name        = "${var.name}-database"
  description = "PostgreSQL from the m7gtw gateway only"
  vpc_id      = aws_vpc.gateway.id
  ingress {
    description     = "PostgreSQL from the gateway"
    from_port       = 5432
    to_port         = 5432
    protocol        = "tcp"
    security_groups = [aws_security_group.gateway.id]
  }
}

# --- Database

resource "random_password" "database" {
  length = 32
  # Letters and digits only: the password is part of a URL.
  special = false
}

resource "aws_db_subnet_group" "gateway" {
  name       = var.name
  subnet_ids = aws_subnet.private[*].id
}

resource "aws_db_instance" "gateway" {
  identifier                = "${var.name}-db"
  engine                    = "postgres"
  engine_version            = "16"
  instance_class            = var.database_instance_class
  allocated_storage         = var.database_storage_gb
  storage_type              = "gp3"
  storage_encrypted         = true
  db_name                   = "gateway"
  username                  = "gateway"
  password                  = random_password.database.result
  db_subnet_group_name      = aws_db_subnet_group.gateway.name
  vpc_security_group_ids    = [aws_security_group.database.id]
  publicly_accessible       = false
  multi_az                  = false
  backup_retention_period   = var.database_backup_days
  deletion_protection       = var.deletion_protection
  skip_final_snapshot       = !var.deletion_protection
  final_snapshot_identifier = "${var.name}-db-final"
  apply_immediately         = true
}

# --- Secrets: free SecureString parameters, read by ECS when the task starts.

resource "aws_ssm_parameter" "gateway" {
  for_each = local.secret_names
  name     = "/${var.name}/${each.value}"
  type     = "SecureString"
  value    = local.secrets[each.value]
}

# --- Service

resource "aws_cloudwatch_log_group" "gateway" {
  name              = "/ecs/${var.name}"
  retention_in_days = 30
}

# Lets ECS start the task: write its logs and read its parameters. The
# gateway itself runs with no AWS permission at all.
resource "aws_iam_role" "execution" {
  name = "${var.name}-ecs-execution"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect    = "Allow"
      Action    = "sts:AssumeRole"
      Principal = { Service = "ecs-tasks.amazonaws.com" }
    }]
  })
}

resource "aws_iam_role_policy_attachment" "execution" {
  role       = aws_iam_role.execution.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AmazonECSTaskExecutionRolePolicy"
}

resource "aws_iam_role_policy" "execution" {
  name = "read-parameters"
  role = aws_iam_role.execution.id
  policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect   = "Allow"
      Action   = "ssm:GetParameters"
      Resource = "arn:aws:ssm:${var.region}:${data.aws_caller_identity.current.account_id}:parameter/${var.name}/*"
    }]
  })
}

resource "aws_ecs_cluster" "gateway" {
  name = var.name
}

resource "aws_ecs_task_definition" "gateway" {
  family                   = var.name
  requires_compatibilities = ["FARGATE"]
  network_mode             = "awsvpc"
  cpu                      = 256
  memory                   = 512
  execution_role_arn       = aws_iam_role.execution.arn
  runtime_platform {
    operating_system_family = "LINUX"
    cpu_architecture        = "X86_64"
  }
  container_definitions = jsonencode([{
    name      = "gateway"
    image     = "ghcr.io/m7gtw/gateway:${var.gateway_version}"
    essential = true
    # The image writes nothing to its own file system.
    readonlyRootFilesystem = true
    portMappings           = [{ containerPort = 8080, protocol = "tcp" }]
    environment = [
      { name = "PORT", value = "8080" },
      # CloudFront serves HTTPS only: console cookies always carry Secure.
      { name = "GATEWAY_ADMIN_ALLOW_INSECURE_HTTP", value = "false" },
      # server.idle_timeout, longer than the load balancer's idle timeout.
      { name = "GATEWAY_HTTP_IDLE_TIMEOUT", value = "${local.gateway_idle_timeout_seconds}s" },
    ]
    secrets = [for key in sort(tolist(local.secret_names)) : { name = key, valueFrom = aws_ssm_parameter.gateway[key].arn }]
    logConfiguration = {
      logDriver = "awslogs"
      options = {
        "awslogs-group"         = aws_cloudwatch_log_group.gateway.name
        "awslogs-region"        = var.region
        "awslogs-stream-prefix" = "gateway"
      }
    }
  }])
}

resource "aws_lb" "gateway" {
  name               = var.name
  internal           = !local.own_certificate
  load_balancer_type = "application"
  subnets            = local.own_certificate ? aws_subnet.public[*].id : aws_subnet.private[*].id
  security_groups    = [aws_security_group.balancer.id]
  # How long a connection may stay silent: a model call that thinks before
  # its first byte, or a pause between the tokens of a streamed answer.
  idle_timeout               = var.idle_timeout_seconds
  drop_invalid_header_fields = true
  # The public load balancer needs the route to the internet in place.
  depends_on = [aws_route_table_association.public]
}

resource "aws_lb_target_group" "gateway" {
  name        = var.name
  vpc_id      = aws_vpc.gateway.id
  target_type = "ip"
  port        = 8080
  protocol    = "HTTP"
  health_check {
    path                = "/health/ready"
    interval            = 10
    timeout             = 5
    healthy_threshold   = 2
    unhealthy_threshold = 3
  }
  deregistration_delay = 30
}

# HTTPS with your certificate, or plain HTTP inside the network for
# CloudFront's private connection.
resource "aws_lb_listener" "gateway" {
  load_balancer_arn = aws_lb.gateway.arn
  port              = local.own_certificate ? 443 : 80
  protocol          = local.own_certificate ? "HTTPS" : "HTTP"
  certificate_arn   = local.own_certificate ? var.certificate_arn : null
  ssl_policy        = local.own_certificate ? "ELBSecurityPolicy-TLS13-1-2-2021-06" : null
  default_action {
    type             = "forward"
    target_group_arn = aws_lb_target_group.gateway.arn
  }
}

# With your certificate, plain HTTP only answers with a redirect to HTTPS.
resource "aws_lb_listener" "redirect" {
  count             = local.own_certificate ? 1 : 0
  load_balancer_arn = aws_lb.gateway.arn
  port              = 80
  protocol          = "HTTP"
  default_action {
    type = "redirect"
    redirect {
      port        = "443"
      protocol    = "HTTPS"
      status_code = "HTTP_301"
    }
  }
}

resource "aws_ecs_service" "gateway" {
  name            = var.name
  cluster         = aws_ecs_cluster.gateway.id
  task_definition = aws_ecs_task_definition.gateway.arn
  launch_type     = "FARGATE"
  # One task: see "Kubernetes availability" in the docs before more.
  desired_count = 1
  # The first start creates the database schema before it answers.
  health_check_grace_period_seconds = 180
  # apply ends when the gateway answers the load balancer.
  wait_for_steady_state = true

  network_configuration {
    subnets          = aws_subnet.public[*].id
    security_groups  = [aws_security_group.gateway.id]
    assign_public_ip = true
  }
  load_balancer {
    target_group_arn = aws_lb_target_group.gateway.arn
    container_name   = "gateway"
    container_port   = 8080
  }

  depends_on = [
    aws_lb_listener.gateway,
    aws_route_table_association.public,
    aws_iam_role_policy_attachment.execution,
    aws_iam_role_policy.execution,
  ]
}

# --- HTTPS without a certificate of your own: CloudFront gives the address
# and its certificate, and reaches the internal load balancer through a
# private connection into the network. None of this exists when
# certificate_arn is set.

resource "aws_cloudfront_vpc_origin" "gateway" {
  count = local.own_certificate ? 0 : 1
  vpc_origin_endpoint_config {
    name                   = var.name
    arn                    = aws_lb.gateway.arn
    http_port              = 80
    https_port             = 443
    origin_protocol_policy = "http-only"
    origin_ssl_protocols {
      items    = ["TLSv1.2"]
      quantity = 1
    }
  }
  depends_on = [aws_internet_gateway.gateway]
}

# AWS's managed policies: never cache, and pass every header, cookie and
# query string of the request to the gateway.
data "aws_cloudfront_cache_policy" "disabled" {
  name = "Managed-CachingDisabled"
}

data "aws_cloudfront_origin_request_policy" "all_viewer" {
  name = "Managed-AllViewer"
}

resource "aws_cloudfront_distribution" "gateway" {
  count           = local.own_certificate ? 0 : 1
  enabled         = true
  comment         = var.name
  is_ipv6_enabled = true
  http_version    = "http2and3"
  # North America and Europe edges; the cheapest class.
  price_class = "PriceClass_100"

  origin {
    origin_id   = "gateway"
    domain_name = aws_lb.gateway.dns_name
    vpc_origin_config {
      vpc_origin_id = aws_cloudfront_vpc_origin.gateway[0].id
      # The longest CloudFront waits for the first byte and between bytes.
      origin_read_timeout = var.response_timeout_seconds
      # Below the gateway's idle timeout (gateway_idle_timeout_seconds),
      # so CloudFront closes an idle connection before the gateway does.
      origin_keepalive_timeout = 60
    }
  }

  default_cache_behavior {
    target_origin_id         = "gateway"
    viewer_protocol_policy   = "redirect-to-https"
    allowed_methods          = ["GET", "HEAD", "OPTIONS", "PUT", "POST", "PATCH", "DELETE"]
    cached_methods           = ["GET", "HEAD"]
    cache_policy_id          = data.aws_cloudfront_cache_policy.disabled.id
    origin_request_policy_id = data.aws_cloudfront_origin_request_policy.all_viewer.id
    # Compression would buffer a streamed answer.
    compress = false
  }

  restrictions {
    geo_restriction {
      restriction_type = "none"
    }
  }
  viewer_certificate {
    cloudfront_default_certificate = true
  }

  depends_on = [aws_ecs_service.gateway]
}
