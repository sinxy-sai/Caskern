#!/usr/bin/env bash
# Run on a Linux host as root. All state lives in a fresh private directory.
set -euo pipefail
bin="$(realpath "${1:-./dist/caskern}")"
export CASKERN_HOME
CASKERN_HOME="$(mktemp -d /var/tmp/caskern-test.XXXXXXXX)"
cleanup() {
  "$bin" stop -t 0 worker >/dev/null 2>&1 || true
  if [[ "$CASKERN_HOME" == /var/tmp/caskern-test.???????? ]]; then
    rm -rf -- "$CASKERN_HOME"
  fi
}
trap cleanup EXIT
"$bin" version
"$bin" images
"$bin" run --rm --name first caskern/hello | tee "$CASKERN_HOME/out"
grep -q 'Host: first  PID: 1' "$CASKERN_HOME/out"
if "$bin" inspect first 2>/dev/null; then exit 1; fi
echo 'PASS offline image, PID + UTS and auto-removal'

id=$("$bin" run -d --name worker caskern/hello --watch)
"$bin" ps | grep worker
for i in {1..40}; do
  if "$bin" logs "$id" | grep -q 'Waiting for a stop signal'; then break; fi
  sleep .1
done
"$bin" logs "$id" | grep 'Hello from Caskern'
if "$bin" rm worker || "$bin" rmi caskern/hello || "$bin" run --name worker caskern/hello; then exit 1; fi
"$bin" stop worker
"$bin" start "$id"
"$bin" stop "$id"
"$bin" ps -a
"$bin" rm worker
echo 'PASS detached lifecycle, name conflicts, image in use and logs'

# Create an entirely local test image using the host shell and its loader.
files=(bin/sh bin/cat)
while read -r file; do files+=("${file#/}"); done < <(ldd /bin/sh /bin/cat | awk '/=> \// {print $3} /^[[:space:]]*\// && !/:$/ {print $1}' | sort -u)
tar -C / -chf - "${files[@]}" | "$bin" import - shell:local
"$bin" run --name writer -e TEST_VAR=ok shell:local /bin/sh -c '
  set -e
  test "$TEST_VAR" = ok
  test "$$" = 1
  test ! -e /proc/2
  test -e /dev/null
  test ! -e /var/lib/caskern
  echo pass >> /written
  cat /written
  cat /proc/self/status | while read -r k v; do
    if [ "$k" = "CapEff:" ]; then test "$v" = 0000000000000000 || exit 1; fi
    if [ "$k" = "NoNewPrivs:" ]; then test "$v" = 1 || exit 1; fi
  done'
"$bin" start writer
for i in {1..40}; do
  if ! "$bin" ps | grep -q writer; then break; fi
  sleep .1
done
test "$("$bin" logs writer | grep -c '^pass$')" = 3
"$bin" run --rm shell:local /bin/sh -c 'test ! -f /written'
"$bin" rm writer
echo 'PASS tar import, environment, capability drop and persistent private overlay'
result=0
"$bin" run --name failure shell:local /bin/sh -c 'echo fail >&2; exit 23' || result=$?
test "$result" = 23
"$bin" logs failure | grep fail
"$bin" inspect failure | grep '"exitCode": 23'
"$bin" rm failure
if "$bin" run --rm shell:local /missing; then exit 1; fi
"$bin" rmi shell:local
echo 'PASS exit codes, stderr and invalid command handling'
if grep -qw memory /sys/fs/cgroup/cgroup.subtree_control && grep -qw pids /sys/fs/cgroup/cgroup.subtree_control; then
  "$bin" run --rm --memory 64 --pids-limit 32 caskern/hello
  echo 'PASS cgroup v2 limits'
else
  echo 'SKIP memory/pids controllers not delegated'
fi
