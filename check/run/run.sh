#!/usr/bin/env bash
# The run job's one script: it runs the repository's verify command, records
# what happened as data and exits 0 whatever verify returned. The job's own
# conclusion means "the result was recorded", never "the tests pass".
#
# Everything this writes is a claim of a job that ran pull request code. The
# verdict job reads it as data and trusts none of it.
#
# Environment (set by action.yml):
#   BG_SIDE      base or head
#   BG_VERIFY    the verify command, run with bash -e -o pipefail -c
#   BG_REPORTS   extra report globs relative to the workspace, one per line
#   BG_OUT       the directory to write the result to (artifact bg-result-<side>)
#   BG_MERGE_SHA, BG_BASE_SHA, BG_HEAD_SHA   the merge commit and its parents,
#                recorded by check/checkout; read from git when unset
#   RUNNER_OS, RUNNER_TEMP

set +e
set -u

MAX_FILES=200
MAX_BYTES=${BG_MAX_BYTES:-$((48 * 1024 * 1024))} # one budget for both launches of a leg
MAX_LOG_BYTES=$((1024 * 1024))
MAX_LOG_LINES=200

side=${BG_SIDE:-}
verify=${BG_VERIFY:-}
out=${BG_OUT:?BG_OUT is required}
workspace=$(pwd -P)
scratch=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/bg-run.XXXXXX")

merge_sha=${BG_MERGE_SHA:-$(git rev-parse HEAD 2>/dev/null)}
base_sha=${BG_BASE_SHA:-$(git rev-parse 'HEAD^1' 2>/dev/null)}
head_sha=${BG_HEAD_SHA:-$(git rev-parse 'HEAD^2' 2>/dev/null)}

rm -rf "$out"
mkdir -p "$out"

truncated=false
files=0
bytes=0

# copy_file SRC DEST: one regular file, within the caps; else mark truncated.
copy_file() {
  local src=$1 dest=$2 size
  if [ -L "$src" ] || [ ! -f "$src" ]; then return; fi
  size=$(wc -c <"$src" | tr -d ' ')
  if [ "$files" -ge "$MAX_FILES" ] || [ $((bytes + size)) -gt "$MAX_BYTES" ]; then
    truncated=true
    return
  fi
  mkdir -p "$(dirname "$dest")"
  cp "$src" "$dest" 2>/dev/null || return
  files=$((files + 1))
  bytes=$((bytes + size))
}

# collect SRCDIR DESTDIR: BG_REPORT_DIR's files, then the globbed ones.
collect() {
  local src=$1 dest=$2 f rel pat
  files=0
  mkdir -p "$dest"
  while IFS= read -r -d '' f; do
    copy_file "$f" "$dest/${f#"$src"/}"
  done < <(find "$src" -type f -print0 2>/dev/null | sort -z)
  (
    cd "$workspace" || exit 0
    shopt -s globstar nullglob dotglob
    IFS=
    while IFS= read -r pat; do
      pat=${pat#"${pat%%[![:space:]]*}"}
      pat=${pat%"${pat##*[![:space:]]}"}
      case "$pat" in '' | /* | *..*) continue ;; esac
      for rel in $pat; do
        printf '%s\0' "$rel"
      done
    done <<<"${BG_REPORTS:-}"
  ) | sort -zu >"$scratch/globbed"
  while IFS= read -r -d '' rel; do
    copy_file "$workspace/$rel" "$dest/_workspace/$rel"
  done <"$scratch/globbed"
}

# launch N: one run of verify into a fresh report directory outside the
# workspace; sets exit_n, seconds_n and the log. Verify output is shown live.
launch() {
  local n=$1 dir start
  dir="$scratch/reports.$n"
  mkdir -p "$dir"
  start=$(date +%s)
  {
    BG_REPORT_DIR=$dir bash -e -o pipefail -c "$verify" 2>&1 </dev/null
    echo "$?" >"$scratch/exit.$n"
  } | tee "$scratch/log.$n"
  exit_code=$(cat "$scratch/exit.$n" 2>/dev/null || echo 1)
  seconds=$(($(date +%s) - start))
  collect "$dir" "$out/$([ "$n" = 1 ] && echo reports || echo "reports.$n")"
  runs="$runs${runs:+,}{\"exit\":$exit_code,\"seconds\":$seconds}"
  last_log="$scratch/log.$n"
}

runs=''
exit_code=0
seconds=0
last_log=/dev/null

launch 1
if [ "$side" = head ] && [ "$exit_code" -ne 0 ]; then
  launch 2
fi

tail -n "$MAX_LOG_LINES" "$last_log" 2>/dev/null | tail -c "$MAX_LOG_BYTES" >"$out/log.tail"

jq -n \
  --arg side "$side" --arg merge "$merge_sha" --arg base "$base_sha" --arg head "$head_sha" \
  --arg verify "$verify" --arg os "${RUNNER_OS:-}" --argjson runs "[$runs]" --argjson truncated "$truncated" \
  '{schema: 1, side: $side, merge_sha: $merge, base_sha: $base, head_sha: $head, verify: $verify,
    runs: $runs, runner_os: $os, truncated: $truncated}' >"$out/meta.json"

rm -rf "$scratch"
exit 0
