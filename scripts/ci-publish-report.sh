#!/usr/bin/env bash
# Commit the latest CI benchmark report back to the default branch.
set -euo pipefail

report=${1:?usage: ci-publish-report.sh <report-file>}
branch=${GITHUB_REF_NAME:?GITHUB_REF_NAME is required}

if [ ! -f "$report" ]; then
  echo "report file $report does not exist" >&2
  exit 1
fi

mkdir -p docs
cp "$report" docs/benchmark-report.md

git config user.name "github-actions[bot]"
git config user.email "41898282+github-actions[bot]@users.noreply.github.com"
git add docs/benchmark-report.md
if git diff --cached --quiet; then
  echo "benchmark report is unchanged"
  exit 0
fi

git commit -m "docs: update latest CI benchmark report [skip ci]"
git pull --rebase origin "$branch"
git push origin "HEAD:$branch"
