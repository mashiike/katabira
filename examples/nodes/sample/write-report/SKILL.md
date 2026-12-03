---
name: write-report
description: 統合結果をレポートとして保存する
allowed-tools: Edit(reports/**)
metadata:
  tags: "gemini-claude gemini-gpt claude-gpt"
---

次の二つのノード結果を ReadNodeResult で取得してください。

- 比較結果: {{ ref('synthesis') }}
- 保存先の準備結果: {{ ref('prepare-report') }}

比較結果を読みやすい Markdown レポートにして、保存先の準備結果にある report_dir の中の report.md に Write ツールで保存してください。
Write ツールが返したパスを output.report_path に入れてください。
