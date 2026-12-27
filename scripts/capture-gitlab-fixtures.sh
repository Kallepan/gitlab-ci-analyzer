#!/usr/bin/env bash
set -euo pipefail

# Capture sanitized GitLab 19.x API responses into the JSON fixture format
# consumed by `cmd/specdrift` (never writes GITLAB_TOKEN to disk).
#
# Required env vars:
#   GITLAB_URL   (e.g. https://gitlab.example.com)
#   GITLAB_TOKEN (read_api token)
#   PROJECT_ID
#   PIPELINE_ID
#   JOB_ID
# Optional:
#   REF          (default: main)
#   OUT_FILE     (default: testdata/fixtures/captured.json)

: "${GITLAB_URL:?Set GITLAB_URL}"
: "${GITLAB_TOKEN:?Set GITLAB_TOKEN}"
: "${PROJECT_ID:?Set PROJECT_ID}"
: "${PIPELINE_ID:?Set PIPELINE_ID}"
: "${JOB_ID:?Set JOB_ID}"

REF="${REF:-main}"
OUT_FILE="${OUT_FILE:-testdata/fixtures/captured.json}"
BASE="${GITLAB_URL%/}"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

capture() {
  local name="$1" method="$2" path="$3" body_data="${4:-}"
  local hdr="$TMP_DIR/${name}.hdr"
  local out="$TMP_DIR/${name}.body"
  local status

  if [[ "$method" == "POST" ]]; then
    status="$(curl -sS -D "$hdr" -o "$out" -w '%{http_code}' \
      -X POST -H "PRIVATE-TOKEN: ${GITLAB_TOKEN}" -H "Content-Type: application/json" \
      --data "$body_data" "${BASE}${path}")"
  else
    status="$(curl -sS -D "$hdr" -o "$out" -w '%{http_code}' \
      -H "PRIVATE-TOKEN: ${GITLAB_TOKEN}" "${BASE}${path}")"
  fi

  local ctype
  ctype="$(awk -F': ' 'tolower($1)=="content-type"{print $2}' "$hdr" | tr -d '\r' | tail -n1)"
  printf '%s\n' "$method" > "$TMP_DIR/${name}.method"
  printf '%s\n' "$path" > "$TMP_DIR/${name}.path"
  printf '%s\n' "$status" > "$TMP_DIR/${name}.status"
  printf '%s\n' "$ctype" > "$TMP_DIR/${name}.ctype"
}

capture version GET "/api/v4/version"
capture personal_access_tokens_self GET "/api/v4/personal_access_tokens/self"
capture projects GET "/api/v4/projects?membership=true&simple=true&per_page=10"
capture pipelines GET "/api/v4/projects/${PROJECT_ID}/pipelines?per_page=10"
capture jobs GET "/api/v4/projects/${PROJECT_ID}/pipelines/${PIPELINE_ID}/jobs?include_retried=false&per_page=100"
capture job_trace GET "/api/v4/projects/${PROJECT_ID}/jobs/${JOB_ID}/trace"
capture ci_lint POST "/api/v4/projects/${PROJECT_ID}/ci/lint" "{\"dry_run\":true,\"include_merged_yaml\":true,\"ref\":\"${REF}\"}"
capture repository_raw_file GET "/api/v4/projects/${PROJECT_ID}/repository/files/.gitlab-ci.yml/raw?ref=${REF}"

mkdir -p "$(dirname "$OUT_FILE")"
python3 - "$TMP_DIR" "$OUT_FILE" <<'PY'
import json, pathlib, sys
tmp = pathlib.Path(sys.argv[1])
out_path = pathlib.Path(sys.argv[2])
names = [
    "version",
    "personal_access_tokens_self",
    "projects",
    "pipelines",
    "jobs",
    "job_trace",
    "ci_lint",
    "repository_raw_file",
]
fixtures = []
for n in names:
    fixtures.append({
        "name": n,
        "method": (tmp / f"{n}.method").read_text().strip(),
        "path": (tmp / f"{n}.path").read_text().strip(),
        "status": int((tmp / f"{n}.status").read_text().strip()),
        "contentType": (tmp / f"{n}.ctype").read_text().strip(),
        "body": (tmp / f"{n}.body").read_text(errors="replace"),
    })
out_path.write_text(json.dumps(fixtures, indent=2) + "\n")
print(f"Wrote {len(fixtures)} fixtures to {out_path}. Review and sanitize before committing.")
PY
