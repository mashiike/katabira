# katabira

katabira is a CLI that runs a workflow of LLM agent skills and shell scripts as a DAG.

- Each node is a `SKILL.md` (an LLM agent) or a `*.sh` script under `nodes/`.
- Nodes depend on each other through `{{ ref('node') }}` in their templates.
- Tools available to a skill are declared with `allowed-tools`, following the [Agent Skills](https://agentskills.io/specification) specification.
- Every run keeps its input, node results, and traces under `.katabira/runs/`, and an interrupted run can be resumed.
- `katabira serve` starts runs from authenticated webhooks, locally or on AWS Lambda.

katabira is at v0.0.0: the project file format (`config-version: v0`) and the run file format (`run-format-version: v0`) may still change.

## Install

katabira needs Go 1.26 or later.

```sh
go install github.com/mashiike/katabira@latest
```

## Quick start

```sh
katabira init my-project
katabira graph --project my-project
echo 'Compare these LLMs' | katabira run --project my-project
echo 'Compare Gemini and Claude' | katabira run --project my-project --tag gemini-claude
```

`init` asks for a project name, a default provider, and a model, and writes a sample that compares LLMs: `criteria` decides the comparison criteria and a report directory, `gemini`, `claude`, and `gpt` research it on separate branches, `synthesis` merges them, and `prepare-report` and `write-report` save a report under `reports/`. Set the API keys of the providers you use (`GOOGLE_API_KEY`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`) before running.

To start the same workflow from a webhook:

```sh
export KATABIRA_WEBHOOK_TOKEN=$(openssl rand -hex 32)
katabira serve --project my-project --listen 127.0.0.1:8080
curl -X POST -H "Authorization: Bearer $KATABIRA_WEBHOOK_TOKEN" \
  --data 'Compare Gemini and Claude' http://127.0.0.1:8080/compare/gemini-claude
```

## Commands

| Command | What it does |
|---|---|
| `katabira init [dir]` | Create a sample project. |
| `katabira run` | Read a request from standard input and run the workflow once. In a terminal, type one line; pipe a file for multi-line requests. Flags: `--project`, `--tag`, `--resume <run-id>`, `--profiles`, `--profile`. |
| `katabira serve` | Serve the webhook endpoints in `katabira.yml`. Flags: `--project`, `--listen` (default `127.0.0.1:8080`), `--profiles`, `--profile`. |
| `katabira graph [node]` | Draw the dependency graph, optionally around one node (`--depth`, default 2). |
| `katabira clean` | Remove run artifacts. `--dry-run` shows what would be removed. |

## Project layout

```
my-project/
├── katabira.yml      # project config
├── profiles.yml      # provider credentials and defaults
└── nodes/
    └── sample/
        ├── schema.yml        # node output schemas and config
        ├── criteria/SKILL.md # a Skill node; its directory may hold more files
        └── prepare-report.sh # a shell node
```

`nodes/` is searched recursively. A directory with a `SKILL.md` is a Skill node whose ID is the directory name; files below it belong to the skill. Every other `*.sh` file is a shell node whose ID is the file name without `.sh`.

### katabira.yml

```yaml
config-version: v0
name: my-project
profile: main          # profile in profiles.yml

nodes:                 # config for nodes, by directory under nodes/
  +provider: bedrock
  +model: global.anthropic.claude-sonnet-5-5
  sample:
    gemini:
      +provider: gemini
      +model: gemini-flash-latest

endpoints: []          # webhook endpoints, see "Webhooks"

permissions:
  deny:                # project-wide tool deny rules
    - Read(.env)
```

Keys starting with `+` (`+provider`, `+model`, `+bash-envs`, `+tags`) set config; other keys name the next directory or node. Deeper levels win.

### Node config

A node's provider, model, tags, and the environment variables its Bash tool may see (`bash-envs`) come from four places, strongest first:

1. `SKILL.md` frontmatter (`metadata`)
2. the schema file's `config:`
3. `katabira.yml` `nodes:`
4. the profile's `default`

`provider` and `model` take the strongest value set; `bash-envs` and `tags` are combined from all of them. A `SKILL.md` frontmatter follows the Agent Skills specification: only its top-level fields are accepted, and katabira's settings go under `metadata`, whose values are space-separated strings:

```yaml
---
name: criteria
description: Decide the comparison criteria
allowed-tools: Read Grep WebSearch
metadata:
  provider: bedrock
  model: global.anthropic.claude-sonnet-5-5
  tags: "gemini-claude gemini-gpt"
  bash-envs: "GH_TOKEN"
---
```

### Output schemas

A schema file (any `*.yml` under `nodes/`) lists nodes with an optional `config:` and `output:`. `output` describes a flat JSON object whose fields are scalars or arrays of scalars:

```yaml
nodes:
  - name: criteria
    output:
      - {name: request, type: string}
      - {name: criteria, type: array, items: string}
  - name: prepare-report
    description: Create the report directory
    config:
      tags: [gemini-claude]
    output:
      - {name: report_dir, type: string}
```

For a Skill node the schema is added to the agent's instruction; for both kinds the result is validated against it.

### profiles.yml

```yaml
profiles:
  main:
    default:
      provider: bedrock
      model: global.anthropic.claude-sonnet-5-5
    providers:
      anthropic:
        auth:
          type: api_key
          api_key: "{{ env('ANTHROPIC_API_KEY') }}"
      bedrock:
        auth:
          type: aws
```

| Provider (aliases) | Auth | WebSearch | WebFetch |
|---|---|---|---|
| `gemini` (`google`) | `api_key` | yes | yes |
| `anthropic` (`claude`) | `api_key`, or `wif` (workload identity federation from AWS STS, GitHub Actions, or gcloud) | yes | yes |
| `openai` | `api_key` | yes | yes |
| `ollama` | `none` with `base_url` | no | katabira's own fetcher |
| `bedrock` | `aws` (the default AWS credential chain) | yes | katabira's own fetcher |

Profile values may use `env()` only. When the project has no `profiles.yml` and no profile is named by `--profiles`, `--profile`, or `katabira.yml`, a built-in profile configures every provider with the same settings `katabira init` writes, reading API keys from `GOOGLE_API_KEY`, `ANTHROPIC_API_KEY`, and `OPENAI_API_KEY`. Only the providers used by the selected Skill nodes are built, before any node runs, so a bad credential stops the run early.

## How a run works

1. Read the request. With `--tag NAME`, select only nodes carrying that tag; otherwise select every node.
2. Render every node template once to collect `ref()` calls, build the DAG, and reject cycles.
3. Run nodes one at a time in dependency order. A node whose upstream did not succeed is `skipped`.
4. Save each node's result to `.katabira/runs/<run-id>/nodes/<id>/result.json`.

A result has `status` (`success`, `failed`, `skipped`, `skip_downstream`, or `canceled`), `raw` (the original text), `output` (the validated object, or the text when the node has no schema), and `remarks`. The run fails when any node failed.

### Templates

Node bodies are [Gonja](https://github.com/nikolalohinski/gonja) (Jinja-like) templates, rendered once to find dependencies and again with real values just before the node runs.

| Name | Meaning |
|---|---|
| `ref('id')` | Depend on node `id`. In a shell node it renders the path of the upstream `result.json`; in a Skill node it renders an ID that the `ReadNodeResult` tool accepts. |
| `selected('id')` | Whether `id` is selected in this run, so a shared node can `ref()` only the selected branches. |
| `env('NAME', 'default')` | An environment variable. |
| `execute` | `false` while dependencies are collected, `true` when the node runs. |
| `run_id` | The run ID. |
| `shell_quote` | A filter that quotes a value for `/bin/sh`. |

Undefined variables are errors. `if`, `for`, `set`, and `raw` are available; `include`, `extends`, `import`, and `macro` are disabled. Wrap literal `{{ }}` in `{% raw %}`.

### Shell nodes

A shell node runs with `/bin/sh` in the project directory and reports its result by writing JSON to the file in `$KATABIRA_RESULT_FILE`:

```sh
#!/bin/sh
set -eu
criteria_result={{ ref('criteria') | shell_quote }}
report_dir=$(jq -er '.output.report_dir' "$criteria_result")
mkdir -p -- "$report_dir"
jq -n --arg dir "$report_dir" '{status:"success", output:{report_dir:$dir}}' > "$KATABIRA_RESULT_FILE"
```

Quote every `ref()` and `env()` value with `shell_quote`; upstream output may come from an LLM that read untrusted input.

### Skill nodes

A Skill node runs an LLM agent with the rendered `SKILL.md` body as its instruction. The agent ends with a JSON object `{"status": ..., "output": ..., "remarks": ...}`, where `status` is `success`, `failed`, or `skip_downstream`.

### Resuming

`katabira run --resume <run-id>` continues a run: successful node results are reused, and every other node runs again. A run written in another run format is refused.

### Interrupting

SIGINT or SIGTERM cancels the run: no further node starts, and a node that failed because of the cancellation is recorded as `canceled`. A second signal exits immediately.

## Tool permissions

`allowed-tools` grants a Skill node its tools: `Read`, `Glob`, `Grep`, `Write` (also granted by `Edit(...)`), `Bash`, `ReadNodeResult`, `WebSearch`, and `WebFetch`. Rules use the Claude Code syntax:

```yaml
allowed-tools: Read Grep Edit(reports/**) Bash(git status) Bash(jq:*) WebSearch
```

- File tools work in the project directory and the temp directories; `Read(//abs/path/**)` or `Read(~/path/**)` opens other places.
- These are always denied, whatever the rules say: editing `katabira.yml`, `nodes/**`, `.mcp.json`, and `.git/**`; reading `profiles.yml`, `.katabira/**`, the run artifacts directory, and the selected profile file. Add more in `permissions.deny`.
- A Skill node that changes a protected file fails, and the run stops.
- Bash accepts only plain commands joined by `&&`, `||`, `;`, and `|`. Deny rules apply to redirection targets and to the file operands of `cat`, `head`, `tail`, `sed`, and `tee`, as in Claude Code.
- Bash rules are not a security boundary around files: other commands (`grep -r .`, `tar`, scripts) can still read denied files, and GNU sed's `e` command runs any command. Give Skills that read untrusted input narrow `Bash(...)` rules, or none.
- The Bash tool sees only `PATH`, `HOME`, `USER`, `LANG`, `TMPDIR`, and the variables listed in `bash-envs`.
- `WebFetch` refuses private, loopback, link-local, and carrier-grade NAT addresses.

## Webhooks

`katabira serve` serves the endpoints in `katabira.yml`. A valid request receives `202 Accepted` with a `run_id`, and the run continues in the background. Its status (`accepted`, then `success`, `failed`, or `canceled`) is saved in `.katabira/runs/<run-id>/run.json`.

```yaml
endpoints:
  - path: /compare/gemini-claude
    methods: [POST, PATCH]
    tag: gemini-claude
    auth:
      type: bearer
      token: "{{ env('KATABIRA_WEBHOOK_TOKEN') }}"
    input:
      - {name: request, type: string}

serve:
  max-concurrent-runs: 4   # default 10
  read-timeout: 30s        # time allowed to read a whole request, including its body
```

- `methods` defaults to `[POST]`; GET, POST, PUT, PATCH, and DELETE are supported, and OPTIONS responds automatically.
- Omit `tag` to run every node. Omit `input` to accept a free-form body; with `input`, the body must be a JSON object matching the same field schema as node `output`.
- Every endpoint DAG is validated before the server starts.
- Headers must arrive within 10 seconds and the whole request within `read-timeout`. Bodies over 10 MiB get `413`.
- Requests beyond `max-concurrent-runs` get `429` and create no run. Runs are not queued.
- On SIGINT or SIGTERM the server answers `503`, cancels running runs, and records them as `canceled`. A panic inside a run is recorded as `failed` and does not stop the server.

### Authentication

Every endpoint must declare `auth`. Settings may use `env()`; `type` may not. Requests that fail get `401` before the body is read; OPTIONS is not authenticated.

| `type` | Settings | Request |
|---|---|---|
| `bearer` | `token` | `Authorization: Bearer <token>` |
| `basic` | `username`, `password` | HTTP Basic credentials |
| `oidc` | `issuer`, `audience`, `claims` | `Authorization: Bearer <ID token>` signed by the issuer for the audience, with every listed claim equal to the configured string |
| `none` | | Accepts every request. Use it only when something in front of katabira authenticates, such as a Lambda function URL with IAM auth. |

`oidc` requires at least one claim other than `iss`, `aud`, `exp`, `iat`, and `nbf`, because issuers such as GitHub Actions issue tokens for any audience to any repository. List enough claims to name the caller:

```yaml
    auth:
      type: oidc
      issuer: https://token.actions.githubusercontent.com
      audience: katabira
      claims:
        repository: my-org/my-repo
        ref: refs/heads/main
```

The issuer is discovered on the first request. Until discovery succeeds the endpoint answers `503` with `Retry-After`, and after a failure it waits 30 seconds before trying again.

### AWS Lambda

On Lambda, `serve` accepts HTTP events through [Ridge](https://github.com/fujiwara/ridge) and keeps runs going after the 202 response with [lambroutines](https://github.com/mashiike/lambroutines). Each execution environment takes the next request only after its runs finish, so limit total concurrency with the function's reserved concurrency rather than `max-concurrent-runs`.

Run artifacts go to `/tmp/.katabira/runs/` there, which disappears with the execution environment. Set `KATABIRA_RUNS_DIR` to another writable directory if they must last; it must not contain the project.

## Run artifacts

```
.katabira/runs/<run-id>/
├── input.txt           # the request
├── selection.json      # tag and node order
├── state.json          # node statuses
├── run.json            # webhook runs only
└── nodes/<id>/
    ├── result.json
    └── ...             # rendered template, trace, and the Skill's final answer
```

`KATABIRA_RUNS_DIR` moves the directory that holds the runs. `katabira clean` removes `.katabira/runs/`, or under `KATABIRA_RUNS_DIR` only the subdirectories that are runs.

## Known limitations

- Nodes run one at a time; independent branches do not run in parallel yet.
- A run whose process is killed (SIGKILL, a Lambda timeout) keeps `run.json` at `accepted`.
- There is no HTTP API for run status; read `run.json`.
- MCP servers are not supported yet.

## License

MIT
