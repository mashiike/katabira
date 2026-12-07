#!/bin/sh
set -eu

criteria_result={{ ref('criteria') | shell_quote }}
report_dir=$(jq -er '.output.report_dir | select(type == "string" and length > 0)' "$criteria_result")
case "$report_dir" in
reports/*) ;;
*) echo "report_dir must be a relative path under reports/: $report_dir" >&2; exit 1 ;;
esac
case "/$report_dir/" in
*/../*) echo "report_dir must not contain ..: $report_dir" >&2; exit 1 ;;
esac
mkdir -p -- "$report_dir"
jq -n --arg dir "$report_dir" '{status:"success", output:{report_dir:$dir}}' > "$KATABIRA_RESULT_FILE"
