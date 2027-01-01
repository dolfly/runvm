#!/bin/sh
# do-903-verify-skill.sh — TO independent acceptance test for DO-903
# (internalize create-verification-skill + verify-runvm demo).
#
# Independent of the developer's evidence: re-runs the prove loop against the
# PR-delivered skill and asserts every acceptance criterion from the issue:
#   A1  generator skill is a well-formed skill pack (frontmatter, MIT license)
#   A2  demo feature map: every feature file has exactly the four fixed H2s,
#       no placeholder residue
#   A3  prove: launch -> doctor -> drive -> evidence -> cleanup, and the
#       evidence survives cleanup
#   A4  the claimed uncovered entry point is real: `runvm selftest` on a
#       build-plain binary aborts with exit code 1 at the iOS probe, never
#       reaching the h5 two-colour screenshot path
#
# Usage:
#   tests/acceptance/do-903-verify-skill.sh [artifacts-dir]
#
# Requires: go, curl, python3 (port picker), sha256sum. h5 cases SKIP (not
# fail) when `runvm doctor` reports no usable webview on this machine.

set -eu

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
HARNESS="$ROOT/skills/verify-runvm/runvm-mcp.sh"
ART="${1:-$(mktemp -d "${TMPDIR:-/tmp}/do-903-acceptance-XXXXXX")}"
mkdir -p "$ART"

pass=0; fail=0; skip=0
ok()   { pass=$((pass+1)); echo "PASS  $1"; }
bad()  { fail=$((fail+1)); echo "FAIL  $1"; }
skipit(){ skip=$((skip+1)); echo "SKIP  $1"; }
check() { # check <name> <cmd...>
  name="$1"; shift
  if "$@" >/dev/null 2>&1; then ok "$name"; else bad "$name"; fi
}

# tools/call wraps its payload as a JSON string in result.content[0].text.
# calltext <response.json> prints that payload parsed as JSON.
calltext() {
  python3 -c 'import json,sys; d=json.load(open(sys.argv[1])); print(d["result"]["content"][0]["text"])' "$1"
}

echo "== artifacts: $ART"

# ---------- A1: generator skill pack shape -----------------------------

check "A1.1 create-verification-skill SKILL.md exists" \
  test -f "$ROOT/skills/create-verification-skill/SKILL.md"
check "A1.2 frontmatter name" \
  grep -q '^name: create-verification-skill' "$ROOT/skills/create-verification-skill/SKILL.md"
check "A1.3 frontmatter description" \
  grep -q '^description:' "$ROOT/skills/create-verification-skill/SKILL.md"
check "A1.4 MIT license with Lauren Tan copyright" \
  grep -q 'Copyright (c) 2026 Lauren Tan' "$ROOT/skills/create-verification-skill/LICENSE"
check "A1.5 template example carries the four fixed H2s" \
  sh -c "grep -c '^## ' '$ROOT/skills/create-verification-skill/references/feature-map-example/example-feature.md' | grep -qx 4"
check "A1.6 verify-runvm SKILL.md frontmatter" \
  sh -c "grep -q '^name: verify-runvm' '$ROOT/skills/verify-runvm/SKILL.md' && grep -q '^description:' '$ROOT/skills/verify-runvm/SKILL.md'"

# ---------- A2: feature map shape + no placeholders ---------------------

feat_fail=""
for f in "$ROOT"/skills/verify-runvm/features/*.md; do
  case "$(basename "$f")" in README.md) continue ;; esac
  n="$(grep -c '^## ' "$f")"
  [ "$n" = "4" ] || feat_fail="$feat_fail $(basename "$f"):H2=$n"
  grep -q '^## Sub-features' "$f"                  || feat_fail="$feat_fail $(basename "$f"):no-sub"
  grep -q '^## How to get to it (user POV)' "$f"   || feat_fail="$feat_fail $(basename "$f"):no-how"
  grep -q '^## Driving it with ' "$f"              || feat_fail="$feat_fail $(basename "$f"):no-drive"
  grep -q '^## Gotchas' "$f"                       || feat_fail="$feat_fail $(basename "$f"):no-gotchas"
done
if [ -z "$feat_fail" ]; then ok "A2.1 every feature file has exactly the four fixed H2s"; else bad "A2.1 feature H2 shape:$feat_fail"; fi

if grep -rniE 'TODO|FIXME|TBD|placeholder|占位' "$ROOT/skills/" | grep -v '不留占位符' | grep -q .; then
  bad "A2.2 placeholder residue in skills/"
else
  ok "A2.2 no placeholder residue"
fi

# ---------- A4: uncovered entry point claim (selftest exit code) --------

( cd "$ROOT" && make build-plain >/dev/null 2>&1 )
check "A4.0 build-plain produces bin/runvm" test -x "$ROOT/bin/runvm"

set +e
selftest_out="$(cd "$ROOT" && bin/runvm selftest 2>&1)"
selftest_rc=$?
set -e
echo "$selftest_out" > "$ART/selftest.txt"
[ "$selftest_rc" = "1" ] && ok "A4.1 selftest on build-plain exits 1" || bad "A4.1 selftest exit=$selftest_rc (want 1)"
echo "$selftest_out" | grep -q '✗ ios' \
  && ok "A4.2 abort happens at the iOS probe" || bad "A4.2 no iOS probe failure line"
echo "$selftest_out" | grep -q 'distinct colours' \
  && bad "A4.3 h5 two-colour screenshot unexpectedly reached" \
  || ok "A4.3 h5 two-colour screenshot never reached (early abort confirmed)"

# ---------- A3: prove loop (launch/doctor/drive/evidence/cleanup) -------

mkdir -p "$ART/instance"
( cd "$ROOT" && "$HARNESS" start --policy allow --dir "$ART/instance" ) > "$ART/start.txt"
STARTED=1
trap '[ "$STARTED" = "1" ] && "$HARNESS" stop >/dev/null 2>&1 || true' EXIT
ok "A3.1 launch: harness start ($(cat "$ART/start.txt"))"

"$HARNESS" doctor > "$ART/doctor.txt" 2>&1 || true
grep -q 'bionic sysroot' "$ART/doctor.txt" && ok "A3.2 doctor ran" || bad "A3.2 doctor output missing"

hz="$("$HARNESS" healthz)"
echo "$hz" > "$ART/healthz.txt"
[ "$hz" = "ok" ] && ok "A3.3 healthz ok" || bad "A3.3 healthz=$hz"

"$HARNESS" rpc '{"jsonrpc":"2.0","id":1,"method":"tools/list"}' > "$ART/tools.json"
if python3 - "$ART/tools.json" <<'EOF' > "$ART/tools.assert.txt" 2>&1
import json,sys
d=json.load(open(sys.argv[1]))
names=[t["name"] for t in d["result"]["tools"]]
# The skill doc asserts ">=24 tools including webbrain/h5_pdf" (wording fixed
# via DO-903/#78 after DO-904/#73 grew main to 31). A shrink below 24 means a
# promised tool vanished (fail); growth is reported, not failed.
assert len(names)>=24, f"tool count {len(names)} < 24: {sorted(names)}"
assert "webbrain" in names and "h5_pdf" in names, "core tools missing"
extra=[n for n in names if n.startswith("pi_")]
print(f"tools={len(names)} (>=24 incl. webbrain/h5_pdf; pi_* present: {len(extra)})")
EOF
then ok "A3.4 tools/list: $(cat "$ART/tools.assert.txt")"; else bad "A3.4 $(cat "$ART/tools.assert.txt")"; fi

"$HARNESS" rpc '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"runvm_status","arguments":{}}}' > "$ART/status.json"
calltext "$ART/status.json" | grep -q '"max_sessions"' && ok "A3.5 runvm_status" || bad "A3.5 runvm_status"

token="runvm-verify-DO-903-TO-$$"
"$HARNESS" rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"runvm_write\",\"arguments\":{\"target\":\"verify/to-hello.txt\",\"content\":\"$token\"}}}" > "$ART/write.json"
"$HARNESS" resource "runvm://user/verify/to-hello.txt" > "$ART/read.json"
calltext "$ART/write.json" > "$ART/write-payload.json"
if python3 - "$ART/write-payload.json" "$ART/read.json" "$token" <<'EOF' > "$ART/rw.assert.txt" 2>&1
import json,sys,hashlib
w=json.load(open(sys.argv[1])); r=json.load(open(sys.argv[2])); tok=sys.argv[3]
want=hashlib.sha256(tok.encode()).hexdigest()
got_sha=w["sha256"]
assert got_sha==want, f"write sha256 {got_sha} != {want}"
text=r["result"]["contents"][0]["text"]
assert text==tok, f"read-back {text!r} != {tok!r}"
print("write sha256 == sha256(token) == read-back content")
EOF
then ok "A3.6 runvm_write -> resources/read round-trip, sha256 match"; else bad "A3.6 $(cat "$ART/rw.assert.txt")"; fi

# h5 drive (skip when no webview, per the skill's own precondition rule)
if grep -q '✓ webview' "$ART/doctor.txt"; then
  "$HARNESS" rpc '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"h5_open","arguments":{"target":"data:text/html,<h1 id=hello>hi</h1>","visible":true,"ephemeral":true}}}' > "$ART/h5-open.json"
  sid="$(calltext "$ART/h5-open.json" | python3 -c 'import json,sys; print(json.load(sys.stdin)["session"])' 2>/dev/null || true)"
  if [ -n "$sid" ]; then
    ok "A3.7 h5_open -> $sid"
    "$HARNESS" rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"h5_eval\",\"arguments\":{\"session\":\"$sid\",\"js\":\"document.getElementById('hello').textContent\"}}}" > "$ART/h5-eval.json"
    calltext "$ART/h5-eval.json" | grep -q 'hi' && ok "A3.8 h5_eval -> hi" || bad "A3.8 h5_eval"
    "$HARNESS" rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"h5_eval\",\"arguments\":{\"session\":\"$sid\",\"js\":\"console.log('verify-903-to')\"}}}" > /dev/null
    "$HARNESS" rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"h5_wait_for\",\"arguments\":{\"session\":\"$sid\",\"selector\":\"#hello\",\"timeout_ms\":5000}}}" > "$ART/h5-wait.json"
    calltext "$ART/h5-wait.json" | grep -q '"matched": *true' && ok "A3.9 h5_wait_for matched" || bad "A3.9 h5_wait_for"
    "$HARNESS" rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"h5_console\",\"arguments\":{\"session\":\"$sid\"}}}" > "$ART/h5-console.json"
    calltext "$ART/h5-console.json" | grep -q 'verify-903-to' && ok "A3.10 h5_console captured" || bad "A3.10 h5_console"
    "$HARNESS" rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"h5_screenshot\",\"arguments\":{\"session\":\"$sid\"}}}" > "$ART/h5-shot.json"
    if python3 - "$ART/h5-shot.json" "$ART/h5-page.png" <<'EOF' > "$ART/h5-shot.assert.txt" 2>&1
import json,sys,base64
d=json.load(open(sys.argv[1]))
imgs=[c for c in d["result"]["content"] if c.get("type")=="image"]
assert imgs, "no image item in content"
png=base64.b64decode(imgs[0]["data"])
assert png[:4]==b"\x89PNG", "not a PNG"
open(sys.argv[2],"wb").write(png)
print(f"{len(png)} bytes PNG")
EOF
    then ok "A3.11 h5_screenshot PNG saved ($(cat "$ART/h5-shot.assert.txt"))"; else bad "A3.11 h5_screenshot: $(cat "$ART/h5-shot.assert.txt")"; fi
    "$HARNESS" rpc "{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"h5_close\",\"arguments\":{\"session\":\"$sid\"}}}" > "$ART/h5-close.json"
    grep -q 'closed' "$ART/h5-close.json" && ok "A3.12 h5_close" || bad "A3.12 h5_close"
  else
    bad "A3.7 h5_open returned no session: $(cat "$ART/h5-open.json")"
  fi
else
  skipit "A3.7..A3.12 h5 drive (doctor: no usable webview on this machine)"
fi

"$HARNESS" rpc '{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"runvm_close_all","arguments":{}}}' > "$ART/close-all.json"
ok "A3.13 runvm_close_all"

"$HARNESS" stop > "$ART/stop.txt"
STARTED=0
ok "A3.14 cleanup: harness stop ($(cat "$ART/stop.txt"))"

survive=1
for f in doctor.txt healthz.txt tools.json write.json read.json selftest.txt; do
  [ -s "$ART/$f" ] || { survive=0; echo "  missing evidence: $f"; }
done
[ "$survive" = "1" ] && ok "A3.15 evidence survives cleanup" || bad "A3.15 evidence lost in cleanup"

# ---------- summary ------------------------------------------------------

echo
echo "== summary: $pass passed, $fail failed, $skip skipped"
echo "== artifacts kept at: $ART"
[ "$fail" = "0" ]
