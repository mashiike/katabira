---
name: katabira-project
description: Edit and validate a katabira workflow project. Use when adding or changing nodes, schemas, templates, providers, permissions, or webhook endpoints in a katabira project.
---

# Edit a katabira project

Read the project's `katabira.yml` (or `katabira.yaml`) and the relevant files under `nodes/` before editing. A katabira project is a DAG: a `nodes/**/SKILL.md` directory is an LLM node, and a `nodes/**/*.sh` file is a shell node. Node IDs are directory names or shell file names without `.sh`; IDs must be unique across the project.

## Change a workflow

1. Identify the requested nodes and their dependencies. `ref('id')` and `output('id')` declare dependencies; call them outside branches that depend on an upstream output value so katabira can discover the whole DAG.
2. Keep a node's `SKILL.md` frontmatter compliant with Agent Skills: `name` must match its directory and `description` is required. Put katabira settings such as `provider`, `model`, `tags`, `bash-envs`, and `timeout` under `metadata`. A Skill node needs a provider and model after project and profile defaults are applied.
3. Put output schemas in a `*.yml` file under `nodes/` when a downstream node needs structured values; a Skill node may instead put the same field list as JSON in a `json output-schema` code fence in its `SKILL.md`, but not in both places. Schemas describe flat objects with scalar fields or arrays of scalars. Keep shell node result JSON and Skill node final output consistent with the schema.
4. Treat `allowed-tools` and project `permissions.deny` as access decisions. Grant only the tools and paths the node needs. Do not assume a broad Bash grant is a file security boundary.
5. Quote template values inserted into shell scripts with `shell_quote`. Pass `output()` and `input()` values through `tojson` before `shell_quote` whenever they may be objects, with or without a schema, and prefer passing them whole over reading their fields (`input().channel` works but is discouraged because it breaks when shapes change). Use `ref()` and `ReadNodeResult` rather than embedding untrusted upstream output or the request from `input()` directly into an LLM instruction; a Skill already receives the request as its first message.
6. When editing `endpoints`, keep authentication explicit. An open endpoint needs `auth: {type: none}`; otherwise choose and configure the intended authenticator. Check the endpoint's tag against the nodes it should select. An endpoint with an `input` schema accepts only `application/json` requests; without one, `input()` is JSON only when the request says `application/json`, and text otherwise.

## Check the change

- Run `katabira graph --project <project>` to check the dependency graph, and `katabira validate --project <project>` to check templates, schemas, node config, providers, and endpoints the way `run` and `serve` do before they start.
- For a run that needs no LLM credentials, use shell-only nodes. Otherwise, run the relevant workflow with `katabira run --project <project>` and the needed provider credentials, or state that it was not run.
- Inspect the run's node results under `.katabira/runs/<run-id>/` when diagnosing a failure. Do not edit run artifacts.

Use `katabira --help` and the installed CLI's command help when a flag or behavior is unclear. Do not edit katabira's source repository unless the user asks to change the CLI itself.
