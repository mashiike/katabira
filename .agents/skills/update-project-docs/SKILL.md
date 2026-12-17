---
name: update-project-docs
description: Update katabira's specification, glossary, ADRs, open questions, or roadmap when a documentation or code change affects them.
---

# Update the project docs

Use the document map in [AGENTS.md](../../../AGENTS.md) to decide where the change belongs. Read the full affected section and the sections it links to before editing.

1. State the accepted behavior in [the design](../../../docs/design.md). Rewrite the existing rule, example, or table row in place. Put exceptions beside the rule they qualify. Give a new concept a heading when another section needs to refer to it.
2. Follow the affected settings, commands, and terms through the rest of the docs. Check the [glossary](../../../GLOSSARY.md) for terminology, the [README](../../../README.md) for user-facing examples, and the [roadmap](../../../docs/roadmap.md) for delivery status. Remove a settled item from [open questions](../../../docs/open-questions.md), or narrow it to the part still open.
3. Use an [ADR](../../../docs/adr/) when a decision had real alternatives, is expensive to reverse, and needs its rationale to make sense. Follow AGENTS.md for replacing a released decision.
4. Read the result without relying on the discussion that prompted it. Check relative links and heading anchors, including inbound links if a heading or file moved.

For a code change, look at the affected tests and configuration or CLI entry points before updating the user guide. If the code and the intended specification differ and the request leaves the intended behavior unclear, report both locations and ask which behavior is intended before changing the contract.

## Example

If an accepted change alters which runs can be resumed, revise [実行記録と再開](../../../docs/design.md#実行記録と再開) and the [README's resume instructions](../../../README.md#resuming) together. Check the run-format version rule in AGENTS.md and update an open question only if the change settles it.
