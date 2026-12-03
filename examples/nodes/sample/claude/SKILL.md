---
name: claude
description: Anthropic Claudeを比較条件に沿って調べる
allowed-tools: WebSearch WebFetch
metadata:
  tags: "gemini-claude claude-gpt"
---

比較条件のノード実行 ID: {{ ref('criteria') }}

ReadNodeResult で request と criteria を取得してください。Anthropic Claude について WebSearch でインターネットを調べ、必要なページを WebFetch で確認してから、比較条件ごとの特徴を整理してください。
WebSearch または WebFetch がエラーになった場合は事前学習済み知識でまとめ、その旨と情報の限界を findings に含めてください。確認できていない最新情報は断定しないでください。
