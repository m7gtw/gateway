#!/bin/sh
# Job "unit": the tests of everything that is not the Go product: the
# repository's own scripts (every scripts/test_*.py, which
# scripts/test_ci_jobs.py holds this list to), the clients, the console's
# unit tests, the documentation site and the landing. One argument:
#   contracts  design tokens and OpenAPI validation
#   scripts  the scripts' tests and the clients
#   web      the console's unit tests, the site's tests and builds
# The workflow installs every dependency first; nothing here downloads.
. "$(dirname "$0")/lib.sh"
part=${1:?usage: unit.sh scripts|contracts|console|web}
case "$part" in
scripts)
  ci_console
  # The pipeline's own tooling.
  python3 scripts/test_ci_jobs.py
  python3 scripts/test_ci_changes.py
  python3 scripts/test_check_workflows.py
  go test ./scripts/check-no-local-gate
  python3 scripts/test_check_task_ids.py
  python3 scripts/test_pull_request_body.py
  python3 scripts/test_integration_pipeline.py
  python3 scripts/test_host_isolation.py
  python3 scripts/test_sandbox.py
  python3 scripts/test_gate_fix.py
  python3 scripts/test_normalize_mtimes.py
  go test ./scripts/go-coverage ./scripts/install-ci-tools
  go test ./scripts/go-test-times
  python3 -m unittest discover -s scripts -p test_test_services.py
  python3 -m unittest discover -s scripts -p test_go_test_shards.py
  python3 -m unittest discover -s scripts -p test_deny_network.py
  python3 -m unittest discover -s scripts -p test_gateway_postgres_tests.py
  python3 scripts/test_fuzz_targets.py
  python3 scripts/test_dast_scan.py
  # Release and certification tooling.
  python3 -m unittest discover -s scripts -p test_console_preview.py
  python3 -m unittest discover -s scripts -p test_release_build_flags.py
  python3 -m unittest discover -s scripts -p test_release_trust_keys.py
  python3 scripts/test_quota_live.py
  python3 scripts/test_certify_npx.py
  python3 scripts/test_certify_runtime.py
  python3 scripts/test_sdk_compat_harness.py
  python3 scripts/test_certify_prompt_sdk.py
  python3 scripts/test_semgrep_scan.py
  python3 scripts/test_release_image.py
  go test ./scripts/check-release-version
  python3 scripts/test_backport.py
  python3 scripts/test_new_ee_module.py
  python3 scripts/test_sign_release_image.py
  python3 scripts/test_publish_release_image.py
  GATEWAY_TEST_CHART_REGISTRY=1 go test -count=1 ./scripts/publish-release-chart
  python3 scripts/test_github_release.py
  python3 scripts/test_release_assets.py
  python3 scripts/test_release_evidence.py
  python3 scripts/test_edition_build.py
  python3 scripts/test_inspect_image.py
  python3 scripts/test_check_release_content.py
  # Repository checks.
  python3 scripts/test_check_private_data.py
  python3 scripts/test_check_public_tree.py
  python3 scripts/test_check_product_name.py
  python3 scripts/test_check_engine_names.py
  python3 scripts/test_bootstrap_local_secrets.py
  go test ./scripts/check-tracked-artifacts
  python3 scripts/test_check_pinned_deps.py
  python3 scripts/test_check_sleep_budget_growth.py
  python3 scripts/test_dead_code.py
  python3 scripts/test_deprecated_api.py
  # Documentation and deployment tooling.
  python3 scripts/test_verify_docs.py
  python3 scripts/test_check_paragraph_length.py
  python3 scripts/test_import_bench_snapshot.py
  python3 scripts/test_check_benchmark_site.py
  python3 scripts/test_parameter_sources.py
  python3 scripts/test_check_docs_coverage.py
  python3 scripts/test_check_config_parity.py
  python3 scripts/test_console_fields.py
  python3 scripts/test_check_feature_flags.py
  python3 scripts/test_render_feature_flags.py
  python3 scripts/test_run_quickstart.py
  python3 scripts/test_terraform_local.py
  python3 scripts/test_render_quota_development.py
  python3 scripts/test_offline_bundle.py
  python3 scripts/test_offline_bundle_regression.py
  python3 scripts/test_offline_bundle_v2.py
  python3 scripts/test_offline_bundle_cli.py
  python3 -m unittest discover -s deploy/pii-detector -p 'test_*.py'
  # Security tooling, with the real pinned tools and the network denial: a
  # missing tool is a failure here, never a skipped case.
  python3 scripts/test_check_security_proofs.py
  python3 scripts/test_check_malicious_packages.py
  python3 scripts/test_check_go_capabilities.py
  python3 scripts/test_check_dependency_health.py
  SECURITY_SECRET_TEST_REQUIRE_TOOL=1 python3 scripts/test_security_secrets.py
  SECURITY_CAPTURE_REQUIRE_REAL_TOOL=1 python3 -m unittest discover -s scripts -p 'test_security_capture*.py'
  SECURITY_REPLAY_REQUIRE_DENIAL=1 python3 -m unittest discover -s scripts -p 'test_security_replay.py'
  python3 scripts/test_check_compose.py
  python3 scripts/test_npm_audit.py
  SECURITY_INPUTS_REQUIRE_TOOLS=1 python3 scripts/test_check_security_inputs.py
  # The clients.
  python3 -m unittest discover -s clients/python/tests
  node --test clients/typescript/test/*.test.mjs
  (cd clients/go && GOPROXY=off go vet ./...)
  python3 scripts/deny_network.py -- sh -c 'cd clients/go && GOPROXY=off GOTOOLCHAIN=local exec "$DENYNET" go test -count=1 ./...'
  ;;
contracts)
  # These independent suites run on source fixtures and the locked validator.
  python3 scripts/test_design_tokens.py
  "${OPENAPI_PYTHON:?the locked environment of scripts/openapi-validation-requirements.lock}" scripts/test_verify_openapi.py
  ;;
console)
  ci_console
  npm --prefix web test
  ;;
web)
  ci_console
  npm --prefix web test
  node --test site/analytics/test/*.test.ts site/analytics/test/*.test.mjs
  node --test site/test/*.test.ts
  node web/node_modules/typescript/bin/tsc -p site/analytics/tsconfig.json
  node web/node_modules/typescript/bin/tsc -p site/tsconfig.json
  # The documentation site: its build, its tests and its link check.
  [ -d docs-site/node_modules ] || npm --prefix docs-site ci --offline --no-audit --no-fund
  npm --prefix docs-site run build
  node --test docs-site/test/*.test.mjs
  npm --prefix docs-site run check
  python3 scripts/check-benchmark-site.py
  # The landing and the blog.
  [ -d site/landing/node_modules ] || npm --prefix site/landing ci --offline --ignore-scripts --no-audit --no-fund
  npm --prefix site/landing test
  npm --prefix site/landing run build
  node site/scripts/check-site.mjs --gate
  ;;
*) echo 'usage: unit.sh scripts|contracts|console|web' >&2; exit 2 ;;
esac
