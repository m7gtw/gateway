set +e
f=0
t() { echo "=== $*"; "$@" > /tmp/out.log 2>&1; s=$?; tail -n 25 /tmp/out.log | cut -c1-400; echo "--- exit $s"; [ $s = 0 ] || f=1; }
t python3 scripts/test_ci_changes.py
t python3 scripts/test_ci_jobs.py
t python3 scripts/test_release_evidence.py
t python3 scripts/test_gate_fix.py
t python3 scripts/test_host_isolation.py
t python3 scripts/test_sandbox.py
t python3 -m unittest discover -s scripts -p test_test_services.py
t python3 -m unittest discover -s scripts -p test_gateway_postgres_tests.py
t python3 -m unittest discover -s scripts -p test_go_test_shards.py
t python3 scripts/test_check_workflows.py
t python3 scripts/test_check_pinned_deps.py
t python3 scripts/test_integration_pipeline.py
t python3 scripts/test_pull_request_body.py
t python3 scripts/test_check_no_local_gate.py
t python3 scripts/test_normalize_mtimes.py
t python3 scripts/test_check_security_inputs.py
t python3 scripts/check-workflows.py
t python3 scripts/check-pinned-deps.py
t python3 scripts/check-public-tree.py
t python3 scripts/check-security-inputs.py
t python3 scripts/check-no-local-gate.py
t python3 scripts/pull_request_body.py --help
ls $HOME/.cache/m7gtw-tooling/ 2>/dev/null; ls $HOME/.cache/m7gtw-tooling/*bin* 2>/dev/null | head -30
exit $f
