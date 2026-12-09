---
name: criteria
description: Decide the criteria for comparing LLMs and where to save the report
metadata:
  tags: "gemini-claude gemini-gpt claude-gpt"
---

Read the request and decide request (a summary of it), criteria (the comparison criteria), and report_dir.
report_dir must be a relative path under reports/. If the request names a place to save the report, choose a name for it under reports/.
A shell node creates report_dir, and the report is written inside it.
