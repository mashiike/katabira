---
name: audit-project-docs
description: Audit katabira's documentation as a whole for contradictions, stale status, misplaced specifications, inconsistent terminology, and broken links. Use for a repo-wide docs cleanup or release review.
---

# Audit the project docs

Read [update-project-docs](../update-project-docs/SKILL.md) before making repairs. Record the revision and inspect the working tree so findings can be tied to the version reviewed. Preserve other edits and report findings on sections where a repair would overlap work in progress.

| Read | Check |
| --- | --- |
| [Design](../../../docs/design.md) | State each rule once and compare related sections. Check the code and tests for discrepancies that could affect users. |
| [ADRs](../../../docs/adr/) | Compare the active decisions with the design and follow supersession links. |
| [Open questions](../../../docs/open-questions.md) | Check whether each item is still open and links to the relevant specification. |
| [Roadmap](../../../docs/roadmap.md) | Verify status against the implementation and release scope. Link each item to the specification or unresolved question. |
| [Glossary](../../../GLOSSARY.md) | Check that project terms are defined and used consistently. |
| [README](../../../README.md) and [AGENTS.md](../../../AGENTS.md) | Check that user examples match supported behavior and the document map routes readers to the right files. |

Check relative links and heading anchors throughout. Find obsolete references, duplicated material, and local work notes that entered the committed documentation.

For a cleanup request, fix findings when the intended behavior is clear and the repair preserves it. For a review-only request, report the findings. If a repair would choose a specification, cite both sides with file and line references and ask which behavior is intended. Summarize what was repaired, what requires a decision, and what was left unchecked.
