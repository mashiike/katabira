---
name: write-report
description: Save the combined comparison as a report
allowed-tools: Edit(reports/**)
metadata:
  tags: "gemini-claude gemini-gpt claude-gpt"
---

Read these two node results with ReadNodeResult.

- Comparison: {{ ref('synthesis') }}
- Prepared report directory: {{ ref('prepare-report') }}

Turn the comparison into a readable Markdown report and save it with the Write tool as report.md in the report_dir of the prepared report directory.
Put the path that the Write tool returned in output.report_path.
