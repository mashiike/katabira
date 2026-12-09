---
name: claude
description: Research Anthropic Claude against the comparison criteria
allowed-tools: WebSearch WebFetch
metadata:
  tags: "gemini-claude claude-gpt"
---

Node execution ID of the comparison criteria: {{ ref('criteria') }}

Read request and criteria with ReadNodeResult. Research Anthropic Claude on the web with WebSearch, check the pages you need with WebFetch, and summarize how it fares on each criterion.
If WebSearch or WebFetch fails, answer from what you already know and say so in findings, along with the limits of that knowledge. Do not state recent facts you could not confirm as certain.
