---
name: synthesis
description: 選択されたモデルの調査結果を統合する
metadata:
  tags: "gemini-claude gemini-gpt claude-gpt"
---

今回選択された調査結果を ReadNodeResult で取得してください。

{% if selected('gemini') %}
- Gemini: {{ ref('gemini') }}
{% endif %}
{% if selected('claude') %}
- Claude: {{ ref('claude') }}
{% endif %}
{% if selected('gpt') %}
- GPT: {{ ref('gpt') }}
{% endif %}

比較条件ごとの差を Markdown の comparison にまとめてください。
