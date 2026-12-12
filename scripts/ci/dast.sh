#!/bin/sh
# Job "dynamic scan": the OWASP ZAP API scan against a running gateway
# (scripts/dast-scan.py), one pass per job; the reports go to
# test-results/dast, and the judge job reads each profile's two passes:
#   1  the scanner's self-test and both profiles' inference passes
#   2  the shipped profile's admin pass
#   3  the all-flags profile's admin pass
#   judge DIR  each profile's floors over its two passes' reports in DIR
. "$(dirname "$0")/lib.sh"
[ "${1:-}" = judge ] || ci_services release "$@"
case "${1:?usage: dast.sh 1|2|3|judge DIR}" in
1)
  ci_console
  python3 scripts/dast-scan.py --self-test
  python3 scripts/dast-scan.py --profile shipped --pass inference --report test-results/dast/shipped-inference
  python3 scripts/dast-scan.py --profile all-flags --pass inference --report test-results/dast/all-flags-inference
  ;;
2) ci_console; python3 scripts/dast-scan.py --profile shipped --pass admin --report test-results/dast/shipped-admin ;;
3) ci_console; python3 scripts/dast-scan.py --profile all-flags --pass admin --report test-results/dast/all-flags-admin ;;
judge)
  reports=${2:?dast.sh judge DIR}
  python3 scripts/dast-scan.py --judge "$reports/shipped-inference" "$reports/shipped-admin"
  python3 scripts/dast-scan.py --judge "$reports/all-flags-inference" "$reports/all-flags-admin"
  ;;
*) echo 'usage: dast.sh 1|2|3|judge DIR' >&2; exit 2 ;;
esac
