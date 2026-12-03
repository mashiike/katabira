#!/bin/sh
set -eu

criteria_result={{ ref('criteria') | shell_quote }}
report_dir=$(jq -er '.output.report_dir | select(type == "string" and length > 0)' "$criteria_result")
mkdir -p -- "$report_dir"
jq -n --arg dir "$report_dir" '{status:"success", output:{report_dir:$dir}}' > "$KATABIRA_RESULT_FILE"
