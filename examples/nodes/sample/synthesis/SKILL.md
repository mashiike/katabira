---
name: synthesis
description: Combine the research on the selected models
metadata:
  tags: "gemini-claude gemini-gpt claude-gpt"
---

Read the research results selected for this run with ReadNodeResult.

{% if selected('gemini') %}
- Gemini: {{ ref('gemini') }}
{% endif %}
{% if selected('claude') %}
- Claude: {{ ref('claude') }}
{% endif %}
{% if selected('gpt') %}
- GPT: {{ ref('gpt') }}
{% endif %}

Write the differences for each criterion as Markdown in comparison.
