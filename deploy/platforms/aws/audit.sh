#!/bin/sh
# Lists what an m7gtw install still holds in an AWS account and region. Run
# it after terraform destroy: it prints every resource left and exits 1 when
# there is one, 0 when the region holds nothing of the install.
#
#   [REGION=us-east-1] [NAME=m7gtw] sh audit.sh
#
# It only reads. CloudFront is global: its two checks do not depend on REGION.
set -u
region=${REGION:-us-east-1}
name=${NAME:-m7gtw}
command -v aws >/dev/null 2>&1 || { echo "the AWS CLI is not on PATH" >&2; exit 64; }

# Warnings go to a file: only what a listing prints counts as a resource.
errors=$(mktemp)
trap 'rm -f "$errors"' EXIT HUP INT TERM
left=0
check() { # check LABEL aws-arguments...
  label=$1
  shift
  if ! found=$(aws "$@" --region "$region" --output text 2>"$errors"); then
    found=$(cat "$errors")
    # A cluster that does not exist holds no service; anything else is a failed check.
    case $found in
      *ClusterNotFoundException*) found= ;;
      *) echo "FAIL  $label: could not list ($(printf '%s\n' "$found" | grep -m 1 .))"; left=$((left + 1)); return ;;
    esac
  fi
  case $found in None) found= ;; esac
  if [ -n "$found" ]; then
    echo "LEFT  $label:"
    printf '%s\n' "$found" | tr '\t' '\n' | sed 's/^/        /'
    left=$((left + 1))
  else
    echo "gone  $label"
  fi
}
tagged="Name=tag:app,Values=$name"
# The install's VPC IDs, or a value that matches nothing when it is gone.
vpcs() {
  ids=$(aws ec2 describe-vpcs --region "$region" --filters "$tagged" --query "Vpcs[].VpcId" --output text 2>/dev/null | tr '\t' ',')
  case $ids in ''|None) echo "vpc-none" ;; *) echo "$ids" ;; esac
}

check "ECS service $name" ecs list-services --cluster "$name" --query "serviceArns"
check "ECS cluster $name" ecs describe-clusters --clusters "$name" --query "clusters[?status!='INACTIVE'].clusterArn"
check "ECS task definitions $name" ecs list-task-definitions --family-prefix "$name" --status ACTIVE --query "taskDefinitionArns"
check "load balancer $name" elbv2 describe-load-balancers --query "LoadBalancers[?LoadBalancerName=='$name'].LoadBalancerArn"
check "target group $name" elbv2 describe-target-groups --query "TargetGroups[?TargetGroupName=='$name'].TargetGroupArn"
check "CloudFront distribution $name" cloudfront list-distributions --query "DistributionList.Items[?Comment=='$name'].Id"
check "CloudFront VPC origin $name" cloudfront list-vpc-origins --query "VpcOriginList.Items[?Name=='$name'].Id"
check "RDS instance $name-db" rds describe-db-instances --query "DBInstances[?DBInstanceIdentifier=='$name-db'].DBInstanceArn"
check "RDS snapshots of $name-db" rds describe-db-snapshots --query "DBSnapshots[?DBInstanceIdentifier=='$name-db'].DBSnapshotArn"
check "RDS subnet group $name" rds describe-db-subnet-groups --query "DBSubnetGroups[?DBSubnetGroupName=='$name'].DBSubnetGroupArn"
check "NAT gateways" ec2 describe-nat-gateways --filter "$tagged" "Name=state,Values=pending,available,deleting" --query "NatGateways[].NatGatewayId"
check "Elastic IP addresses" ec2 describe-addresses --filters "$tagged" --query "Addresses[].AllocationId"
check "network interfaces" ec2 describe-network-interfaces --filters "Name=vpc-id,Values=$(vpcs)" --query "NetworkInterfaces[].NetworkInterfaceId"
check "security groups" ec2 describe-security-groups --filters "$tagged" --query "SecurityGroups[].GroupId"
check "subnets" ec2 describe-subnets --filters "$tagged" --query "Subnets[].SubnetId"
check "route tables" ec2 describe-route-tables --filters "$tagged" --query "RouteTables[].RouteTableId"
check "internet gateway" ec2 describe-internet-gateways --filters "$tagged" --query "InternetGateways[].InternetGatewayId"
check "VPC" ec2 describe-vpcs --filters "$tagged" --query "Vpcs[].VpcId"
check "Parameter Store parameters /$name/" ssm describe-parameters --parameter-filters "Key=Name,Option=BeginsWith,Values=/$name/" --query "Parameters[].Name"
check "IAM role $name-ecs-execution" iam list-roles --query "Roles[?RoleName=='$name-ecs-execution'].RoleName"
check "CloudWatch log group /ecs/$name" logs describe-log-groups --log-group-name-prefix "/ecs/$name" --query "logGroups[?logGroupName=='/ecs/$name'].logGroupName"

if [ "$left" -eq 0 ]; then
  echo "Nothing of $name is left in $region."
  exit 0
fi
echo "$left kind(s) of resource are left or could not be checked."
exit 1
