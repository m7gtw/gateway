#!/bin/sh
# Keeps `kubectl port-forward` to the gateway Service running in the
# background, so the URLs `terraform apply` prints answer as soon as it ends
# (expose = "port-forward", the default). expose.tf calls it; you do not need to.
#
#   status <dir> <port> <kubeconfig> ctx:<context>
#                  plan time (data "external"): prints {"token", "running",
#                  "context"}: the token the running forward was started with,
#                  or a new one when no forward of this folder answers, which
#                  makes the next apply start it; and the context to use (the
#                  given one, else the kubeconfig's current context). The
#                  prefix keeps an empty context an argument: the external
#                  provider drops empty ones
#   start          apply time: starts the forward and waits until the gateway
#                  answers /health/ready through it
#   stop           destroy time, and before a replacement: stops it
#   run <starter> <token>
#                  the background loop that start launches
#
# POSIX sh, ps and curl, for macOS and Linux. Windows is not supported: set
# expose = "none" and run the command the port_forward_command output prints.
#
# Files in the folder's .port-forward/ directory (ignored by Git, never in the zip):
#   supervisor.pid  the `run` loop, which starts kubectl again when it exits:
#                   a forward ends whenever its gateway Pod is replaced
#   kubectl.pid     the kubectl process of the moment
#   token           the token of the resource that started this forward
#   committed       written when start succeeded; until then the loop ends by
#                   itself if start is gone (an interrupted apply)
#   log             what kubectl and this script printed
#
# Before stopping a PID it checks the process command line against a pattern:
# the loop's ends with `port-forward.sh run <starter> <token>`, kubectl's with
# `port-forward svc/<service> <port>:<port>`. ASCII on purpose, since ps may
# escape other characters of a path; and tokens, Service names and ports hold
# no glob characters. So a PID file left by a reboot never makes it stop
# another program.
set -u

fail() {
  printf 'm7gtw port-forward: %s\n' "$*" >&2
  exit 1
}

# True when PID $1 is running and its whole command line matches the glob $2.
is_ours() {
  [ -n "$1" ] || return 1
  args=$(ps -ww -p "$1" -o args= 2>/dev/null) || return 1
  args=${args%"${args##*[! ]}"}
  # shellcheck disable=SC2254 # $2 is a pattern on purpose
  case "$args" in
    $2) return 0 ;;
  esac
  return 1
}

loop_pattern() {
  printf '*port-forward.sh run [0-9]* %s' "$1"
}

read_pid() {
  [ -f "$1" ] || return 0
  head -n 1 "$1" | tr -cd '0-9'
}

read_token() {
  [ -f "$1/token" ] || return 0
  head -n 1 "$1/token" | tr -cd 'A-Za-z0-9_-'
}

# Any HTTP answer on 127.0.0.1:$1 counts: the forward carries it.
answers() {
  curl --noproxy '*' -s -o /dev/null --max-time 3 "http://127.0.0.1:$1/health/ready" 2>/dev/null
}

# A JSON string body: control characters dropped, \ and " escaped.
json_string() {
  printf '%s' "$1" | tr -d '\000-\037' | sed 's/\\/\\\\/g; s/"/\\"/g'
}

status() {
  dir=$1
  port=$2
  kubeconfig=$3
  context=${4#ctx:}
  if [ -z "$context" ] && command -v kubectl >/dev/null 2>&1; then
    context=$(kubectl --kubeconfig "$kubeconfig" config current-context 2>/dev/null) || context=""
  fi
  context=$(json_string "$context")
  token=$(read_token "$dir")
  supervisor=$(read_pid "$dir/supervisor.pid")
  if [ -n "$token" ] && command -v curl >/dev/null 2>&1 && is_ours "$supervisor" "$(loop_pattern "$token")"; then
    # Between two kubectl runs (a Pod replacement) the port is closed for a
    # few seconds: give the loop that long before calling the forward dead.
    i=0
    while [ "$i" -lt 6 ]; do
      if is_ours "$(read_pid "$dir/kubectl.pid")" "*port-forward svc/* $port:*" && answers "$port"; then
        printf '{"token":"%s","running":"true","context":"%s"}\n' "$token" "$context"
        return 0
      fi
      sleep 1
      i=$((i + 1))
    done
  fi
  # A new value changes the resource's trigger, so apply starts the forward.
  printf '{"token":"restart-%s-%s","running":"false","context":"%s"}\n' "$(date -u +%Y%m%dT%H%M%SZ)" "$$" "$context"
}

# The kubectl command, with the kubeconfig file and context Terraform used.
# Run in the background, `exec` makes the background PID kubectl's own.
forward() {
  exec kubectl --kubeconfig "$PF_KUBECONFIG" --context "$PF_CONTEXT" -n "$PF_NAMESPACE" \
    port-forward "svc/$PF_SERVICE" "$PF_LOCAL_PORT:$PF_SERVICE_PORT"
}

# A short wait: a fraction of a second where sleep takes one (macOS, GNU,
# BusyBox), a second elsewhere.
nap() {
  sleep 0.2 2>/dev/null || sleep 1
}

# Sleeps $1 seconds in a way a trap can interrupt.
pause() {
  sleep "$1" &
  sleeper=$!
  wait "$sleeper"
  sleeper=""
}

# True while the loop should go on: its folder (token) is there, and start
# either finished (committed) or is still running.
wanted() {
  [ -f "$PF_DIR/token" ] || return 1
  [ -f "$PF_DIR/committed" ] && return 0
  is_ours "$starter" "*port-forward.sh start"
}

run() {
  starter=$1
  # Started in the background by a script, this loop ignores SIGINT, and
  # nohup makes it ignore SIGHUP (POSIX); stop sends it SIGTERM.
  child=""
  sleeper=""
  trap 'for p in $child $sleeper; do kill "$p" 2>/dev/null; done; [ -n "$child" ] && wait "$child"; rm -f "$PF_DIR/kubectl.pid" "$PF_DIR/supervisor.pid"; exit 0' TERM
  printf '%s\n' "$$" >"$PF_DIR/supervisor.pid"
  quick=0
  delay=1
  while wanted; do
    forward &
    child=$!
    printf '%s\n' "$child" >"$PF_DIR/kubectl.pid"
    began=$(date +%s)
    # Polls rather than waits, so that a TERM is handled at once, and a
    # deleted folder or an interrupted start stops everything within seconds.
    while kill -0 "$child" 2>/dev/null; do
      if ! wanted; then
        kill "$child" 2>/dev/null
        wait "$child"
        rm -f "$PF_DIR/kubectl.pid" "$PF_DIR/supervisor.pid"
        exit 0
      fi
      pause 2
    done
    wait "$child"
    code=$?
    child=""
    rm -f "$PF_DIR/kubectl.pid"
    wanted || break
    if [ $(($(date +%s) - began)) -lt 30 ]; then
      quick=$((quick + 1))
    else
      quick=0
      delay=1
    fi
    # Ten exits in a row, each within 30 s of its start: the cluster is gone or
    # unreachable. Stop, so nothing loops forever; the next apply starts it again.
    if [ "$quick" -ge 10 ]; then
      printf 'm7gtw port-forward: kubectl keeps exiting (last code %s); stopped. Run terraform apply to start it again.\n' "$code"
      rm -f "$PF_DIR/supervisor.pid"
      exit 1
    fi
    printf 'm7gtw port-forward: kubectl exited (code %s); starting it again in %s s\n' "$code" "$delay"
    pause "$delay"
    [ "$delay" -lt 16 ] && delay=$((delay * 2))
  done
  rm -f "$PF_DIR/supervisor.pid"
  exit 0
}

# Stops this folder's forward, if one runs, and waits until its kubectl has
# exited, so the port is free. Never fails: destroy must go on.
halt() {
  token=$(read_token "$PF_DIR")
  supervisor=$(read_pid "$PF_DIR/supervisor.pid")
  if [ -n "$token" ] && is_ours "$supervisor" "$(loop_pattern "$token")"; then
    kill "$supervisor" 2>/dev/null
    i=0
    while is_ours "$supervisor" "$(loop_pattern "$token")" && [ "$i" -lt 50 ]; do
      nap
      i=$((i + 1))
    done
    is_ours "$supervisor" "$(loop_pattern "$token")" && kill -9 "$supervisor" 2>/dev/null
  fi
  # Read after the loop stopped: it may have started a new kubectl meanwhile.
  # The loop stops its kubectl; this covers a loop killed with -9.
  child=$(read_pid "$PF_DIR/kubectl.pid")
  i=0
  while is_ours "$child" "*port-forward svc/$PF_SERVICE $PF_LOCAL_PORT:$PF_SERVICE_PORT" && [ "$i" -lt 50 ]; do
    [ "$i" -eq 0 ] && kill "$child" 2>/dev/null
    [ "$i" -eq 25 ] && kill -9 "$child" 2>/dev/null
    nap
    i=$((i + 1))
  done
  rm -f "$PF_DIR/supervisor.pid" "$PF_DIR/kubectl.pid" "$PF_DIR/token" "$PF_DIR/committed"
}

ready() {
  grep -q "Forwarding from 127.0.0.1:$PF_LOCAL_PORT " "$PF_DIR/log" 2>/dev/null &&
    curl --noproxy '*' -fsS -o /dev/null --max-time 3 "http://127.0.0.1:$PF_LOCAL_PORT/health/ready" 2>/dev/null
}

# True when something already listens on the port, on 127.0.0.1 or on ::1:
# localhost can be either. curl exits 7 when nothing listens (or IPv6 is off).
in_use() {
  for url in "http://127.0.0.1:$PF_LOCAL_PORT/" "http://[::1]:$PF_LOCAL_PORT/"; do
    curl --noproxy '*' -s -o /dev/null --max-time 2 "$url" 2>/dev/null
    [ $? -ne 7 ] && return 0
  done
  return 1
}

# kubectl gives up when neither loopback address is free, and carries on with
# one when only the other is taken: then it never prints the 127.0.0.1 line.
port_taken() {
  grep -q -e "unable to listen on any of the requested ports" -e "address already in use" "$PF_DIR/log" 2>/dev/null && return 0
  grep -q "Forwarding from " "$PF_DIR/log" 2>/dev/null &&
    ! grep -q "Forwarding from 127.0.0.1:$PF_LOCAL_PORT " "$PF_DIR/log" 2>/dev/null
}

start() {
  for tool in kubectl curl ps; do
    command -v "$tool" >/dev/null 2>&1 ||
      fail "$tool is not on PATH, and the port-forward needs it. Install it and run terraform apply again, or set expose = \"none\" and run the command the port_forward_command output prints."
  done
  # BusyBox ps has no -p: without it no PID can be checked, so none could be stopped.
  case "$(ps -ww -p $$ -o args= 2>/dev/null)" in
    *port-forward.sh*) ;;
    *) fail "this ps cannot show a process's command line (ps -ww -p PID -o args=), which the port-forward needs to stop only its own processes. Install procps, or set expose = \"none\" and run the command the port_forward_command output prints." ;;
  esac
  halt
  taken="local port $PF_LOCAL_PORT is already in use on this machine. Stop what listens there, or choose another port: terraform apply -var local_port=8081 (or set local_port in terraform.tfvars)."
  in_use && fail "$taken"
  if [ -z "$PF_CONTEXT" ]; then
    PF_CONTEXT=$(kubectl --kubeconfig "$PF_KUBECONFIG" config current-context 2>/dev/null) ||
      fail "the kubeconfig $PF_KUBECONFIG has no current context (or cannot be read); set kube_context."
  fi
  export PF_CONTEXT
  mkdir -p "$PF_DIR" || fail "cannot create $PF_DIR"
  chmod 700 "$PF_DIR"
  : >"$PF_DIR/log"
  rm -f "$PF_DIR/committed"
  printf '%s\n' "$PF_TOKEN" >"$PF_DIR/token"
  # Interrupted (Ctrl-C on apply): Terraform then marks the resource tainted
  # and will not run its destroy step, so stop the forward here. Terraform
  # may kill this script outright instead; then the loop sees that start is
  # gone before it committed and ends by itself (wanted, above).
  trap 'halt; exit 130' INT TERM HUP
  # Every descriptor redirected, so Terraform does not wait for the loop.
  nohup sh "$PF_SCRIPT" run "$$" "$PF_TOKEN" >>"$PF_DIR/log" 2>&1 </dev/null &
  printf '%s\n' "$!" >"$PF_DIR/supervisor.pid"
  deadline=$(($(date +%s) + PF_TIMEOUT))
  while [ "$(date +%s)" -lt "$deadline" ]; do
    if port_taken; then
      halt
      fail "$taken"
    fi
    if ready; then
      # The trap stays until exit: a signal after this line still stops the
      # forward, so a failed (tainted) resource never leaves one running.
      : >"$PF_DIR/committed"
      printf 'm7gtw port-forward: the gateway answers at http://localhost:%s (log: %s/log)\n' "$PF_LOCAL_PORT" "$PF_DIR"
      exit 0
    fi
    nap
  done
  printf 'm7gtw port-forward: last lines of %s/log:\n' "$PF_DIR" >&2
  tail -n 15 "$PF_DIR/log" >&2
  halt
  fail "the gateway did not answer on http://127.0.0.1:$PF_LOCAL_PORT/health/ready within $PF_TIMEOUT s. Check the Pods (kubectl --kubeconfig $PF_KUBECONFIG --context $PF_CONTEXT -n $PF_NAMESPACE get pods), then run terraform apply again."
}

stop() {
  halt
  rm -f "$PF_DIR/log"
  rmdir "$PF_DIR" 2>/dev/null
  printf 'm7gtw port-forward: stopped the forward of local port %s\n' "$PF_LOCAL_PORT"
  return 0
}

case "${1:-}" in
  status)
    [ "$#" -eq 5 ] || fail "usage: port-forward.sh status <dir> <port> <kubeconfig> ctx:<context>"
    status "$2" "$3" "$4" "$5"
    ;;
  start) start ;;
  stop) stop ;;
  run) run "${2:?usage: port-forward.sh run <starter> <token>}" ;;
  *) fail "usage: port-forward.sh status <dir> <port> <kubeconfig> ctx:<context> | start | stop | run <starter> <token>" ;;
esac
