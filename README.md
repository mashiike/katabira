# katabira

katabira is a CLI that runs a workflow of LLM agent skills and shell scripts as a DAG.

- Each node is a `SKILL.md` (an LLM agent) or a `*.sh` script under `nodes/`.
- Nodes depend on each other through `ref('node')` or `output('node')` in their templates, and read the request with `{{ input() }}`.
- Tools available to a skill are declared with `allowed-tools`, following the [Agent Skills](https://agentskills.io/specification) specification.
- Every run keeps its input, node results, and traces under `.katabira/runs/`, and an interrupted run can be resumed.
- `katabira serve` starts runs from authenticated webhooks, locally or on AWS Lambda.

The project file format (`config-version: v0`) and the run file format (`run-format-version: v0`) may still change. For the project specification and terminology, see the [design](docs/design.md) and [glossary](GLOSSARY.md).

## Install

Download a release binary for Linux or macOS (amd64 or arm64) from [GitHub Releases](https://github.com/mashiike/katabira/releases). Each release has one archive per platform, named `katabira_<version>_<os>_<arch>.tar.gz`, and a `checksums.txt` with their SHA-256 sums.

```sh
VERSION=v0.0.1   # the release to install
OS=linux         # linux or darwin
ARCH=amd64       # amd64 or arm64
curl -fsSLO "https://github.com/mashiike/katabira/releases/download/${VERSION}/katabira_${VERSION}_${OS}_${ARCH}.tar.gz"
tar -xzf "katabira_${VERSION}_${OS}_${ARCH}.tar.gz" katabira
sudo install katabira /usr/local/bin/katabira
```

Compare the archive's SHA-256 with its line in the release's `checksums.txt` before installing. `katabira --version` prints the installed version.

## Quick start

```sh
katabira init my-project
katabira skills install --project my-project
katabira graph --project my-project
katabira validate --project my-project
echo 'Compare these LLMs' | katabira run --project my-project
echo 'Compare Gemini and Claude' | katabira run --project my-project --tag gemini-claude
```

`init` asks for a project name, a default provider, and a model, and writes a sample that compares LLMs: `criteria` decides the comparison criteria and a report directory, `gemini`, `claude`, and `gpt` research it on separate branches, `synthesis` merges them, and `prepare-report` and `write-report` save a report under `reports/`. Set the API keys of the providers you use (`GOOGLE_API_KEY`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`) before running.

`skills install` installs the skill that helps a coding agent edit your katabira project. It uses [skillsmith](https://github.com/Songmu/skillsmith) to install the skill in `<project>/.agents/skills/`. For Claude Code, use `--skills-dir .claude/skills`. Other agents can use `--skills-dir` with their project-level skills directory. The skill is bundled in the katabira binary, so its instructions match the installed CLI. This is separate from the `nodes/**/SKILL.md` files that katabira runs as workflow nodes. Existing skills are left untouched.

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
| `katabira skills install` | Install the bundled project editing skill. Flags: `--project` (default `.`), `--skills-dir` (default `.agents/skills`). |
| `katabira run` | Read a request from standard input and run the workflow once. In a terminal, type one line; pipe a file for multi-line requests. Flags: `--project`, `--tag`, `--input text\|json` (default `text`; `json` makes `input()` return the JSON value), `--resume <run-id>`, `--profiles`, `--profile`. |
| `katabira serve` | Serve the webhook endpoints in `katabira.yml`. Flags: `--project`, `--listen` (default `127.0.0.1:8080`), `--profiles`, `--profile`. |
| `katabira graph [node]` | Draw the dependency graph, optionally around one node (`--depth`, default 2). |
| `katabira validate` | Check the project as `run` and `serve` do before they start, without running any node: templates, dependencies, schemas, node config, providers, plugins, and endpoints. It needs the same credentials and environment variables as `run` and `serve`. Flags: `--project`, `--profiles`, `--profile`. |
| `katabira clean` | Remove run artifacts. `--dry-run` shows what would be removed. |
| `katabira deps` | Download the plugins declared in `katabira.yml` and update `katabira.lock`. Flags: `--project`, `--platform <os>/<arch>` (repeatable), `--update <plugin>` (repeatable). |

## Project layout

```
my-project/
├── .gitignore        # ignores .katabira/
├── katabira.yml      # project config
├── katabira.lock     # plugin versions and checksums, written by katabira deps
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

run:
  timeout: 30m         # the longest one run may take; no limit when omitted
  store: "{{ env('KATABIRA_RUN_STORE', '') }}"  # a local directory for the runs, or an s3:// or gs:// URI that keeps a copy of them
```

Keys starting with `+` (`+provider`, `+model`, `+bash-envs`, `+tags`, `+timeout`) set config; other keys name the next directory or node. Deeper levels win.

### Node config

A node's provider, model, tags, timeout, and the environment variables its Bash tool may see (`bash-envs`) come from four places, strongest first:

1. `SKILL.md` frontmatter (`metadata`)
2. the schema file's `config:`
3. `katabira.yml` `nodes:`
4. the profile's `default`

`provider`, `model`, and `timeout` take the strongest value set; `bash-envs` and `tags` are combined from all of them. `timeout` is a duration such as `90s` or `10m`; without it a node has no time limit. A `SKILL.md` frontmatter follows the Agent Skills specification: only its top-level fields are accepted, and katabira's settings go under `metadata`, whose values are space-separated strings:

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
  timeout: "10m"
---
```

### Output schemas

A schema file (a `*.yml` or `*.yaml` file under `nodes/` outside Skill directories) lists nodes with an optional `config:` and `output:`. `output` describes a flat JSON object whose fields are scalars or arrays of scalars:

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

A Skill node may instead declare its output in its own `SKILL.md`, with the same field list written as JSON in a `json output-schema` code fence. katabira removes the fence from the instruction and adds the JSON Schema built from it, as it does for a schema file. A node may declare its output in only one of the two places; its `config:` can still come from a schema file.

````markdown
```json output-schema
[
  {"name": "summary", "type": "string"},
  {"name": "sources", "type": "array", "items": "string"}
]
```
````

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
| `gemini` (`google`) | `api_key` (Gemini API), `adc` (Vertex AI) | yes | yes |
| `anthropic` (`claude`) | `api_key`, or `wif` (workload identity federation from AWS STS, GitHub Actions, or gcloud) | yes | yes |
| `openai` | `api_key` | yes | yes |
| `ollama` | `none` with `base_url` | no | katabira's own fetcher |
| `bedrock` | `aws` (the default AWS credential chain) | yes | katabira's own fetcher |

Profile values may use `env()` only. When the project has no `profiles.yml` and no profile is named by `--profiles`, `--profile`, or `katabira.yml`, a built-in profile configures every provider with the same settings `katabira init` writes, reading API keys from `GOOGLE_API_KEY`, `ANTHROPIC_API_KEY`, and `OPENAI_API_KEY`. Only the providers used by the selected Skill nodes are built, before any node runs, so a bad credential stops the run early.

To use Gemini through Vertex AI, configure its provider entry in `profiles.yml`:

```yaml
profiles:
  main:
    providers:
      gemini:
        backend: vertex_ai
        project: my-project
        location: global
        auth:
          type: adc
```

Vertex AI uses Application Default Credentials (ADC), including the service account attached to Cloud Run. For local development, use `gcloud auth application-default login` or service account impersonation with `gcloud auth application-default login --impersonate-service-account SERVICE_ACCOUNT_EMAIL`. Give that identity access to Vertex AI. The model, WebSearch, and WebFetch all use the configured backend; Google Search grounding and URL context must be supported by the selected model and location. Existing Gemini API key entries need no changes. `backend: gemini_api` may be set explicitly, but is the default.

## Plugins

A plugin adds a provider that katabira does not have built in. It is an executable named `katabira-plugin-<name>` that katabira starts with [hashicorp/go-plugin](https://github.com/hashicorp/go-plugin) and calls over gRPC.

### Declaring and installing plugins

```yaml
plugins:
  install-path: .katabira/plugins   # default
  packages:
    - name: gateway
      source: github.com/acme/katabira-plugin-gateway
      version: v1.2.0               # a release tag; ranges are not supported
    - name: mydev
      local: dev/mydev              # runs dev/mydev/katabira-plugin-mydev
```

`katabira deps` resolves the declared plugins into `katabira.lock` and installs their executables under `install-path`:

- For a plugin not yet in `katabira.lock`, it reads the release's checksum file and records the sha256 of the asset of every platform. It trusts that file the first time, like aqua and Terraform.
- It downloads the assets of this machine's platform, or of each `--platform` (for example `--platform linux/arm64` when packaging for AWS Lambda from a Mac), and checks them against `katabira.lock`. A release that was replaced after locking fails; `--update <name>` accepts it.
- A plugin already locked and installed is not downloaded again, so `katabira deps` needs no network then.
- Private repositories need a token that can read the repository contents, taken from `GH_TOKEN`, `GITHUB_TOKEN`, or the GitHub CLI login. Only `katabira deps` uses it; `run` and `serve` never contact GitHub.

Commit `katabira.lock`. `.katabira/` is not committed, so run `katabira deps` after a checkout and in CI.

`run` and `serve` start a plugin only when `katabira.lock` matches the `plugins` section of `katabira.yml` and the executable for this platform is installed; otherwise they tell you to run `katabira deps`.

`local` plugins are for developing a plugin. Build the executable into the directory yourself. `katabira.lock` records only the directory, katabira logs a warning each time it starts one, and `serve` refuses to start them.

### Using a plugin

A plugin's name is used like a built-in provider name. Its `profiles.yml` entry is sent to the plugin as JSON after `env()` is rendered, so that is where credentials go. An unquoted value becomes a JSON number or boolean only when its text is exactly that JSON value; otherwise it stays a string, so `012345` arrives as `"012345"`:

```yaml
profiles:
  main:
    default: {provider: gateway, model: my-model}
    providers:
      gateway:
        api_key: "{{ env('GATEWAY_API_KEY') }}"
```

A plugin starts with only `PATH`, `HOME`, `USER`, `LANG`, `LC_*`, and `TMPDIR` from katabira's environment, the same set the Bash tool gets. The plugin's process is stopped when the run ends or `serve` stops. Under `serve`, every request to an endpoint shares one plugin process; a panic in the plugin fails only that call, but if the process exits, the endpoint's runs fail until `serve` is restarted.

### Writing a plugin

In Go, use `github.com/mashiike/katabira/pkg/katabiraplugin`: implement `Provider` (`Configure`, and `GenerateContent` with the signature of ADK's `model.LLM`), optionally `WebSearcher` and `WebFetcher`, and call `katabiraplugin.ServeProvider` from `main`. [`cmd/katabira-plugin-echo`](cmd/katabira-plugin-echo/main.go) is a working example that needs no API key. Other languages implement the gRPC service in [`katabira_plugin_v1.proto`](pkg/katabiraplugin/pluginpb/katabira_plugin_v1.proto) with go-plugin's handshake (`katabiraplugin.Handshake`).

A release that `katabira deps` can install has:

- one `.tar.gz` per platform whose name ends in `_<GOOS>_<GOARCH>.tar.gz`, such as `gateway_v1.2.0_linux_arm64.tar.gz`, with the executable `katabira-plugin-<name>` at the archive root;
- one checksum file named `checksums.txt` or `*_checksums.txt`, in `sha256sum` format.

A GoReleaser configuration that produces this:

```yaml
version: 2
builds:
  - binary: katabira-plugin-gateway
    env: [CGO_ENABLED=0]
    goos: [linux, darwin]
    goarch: [amd64, arm64]
archives:
  - formats: [tar.gz]
    name_template: "{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}"
checksum:
  name_template: checksums.txt
```

## How a run works

1. Read the request: standard input for `katabira run` (text, or JSON with `--input json`), the request body for `serve`. With `--tag NAME`, select only nodes carrying that tag; otherwise select every node.
2. Render every selected node template once to collect `ref()` and `output()` calls, build the DAG, and reject cycles.
3. Run nodes one at a time in dependency order. A node whose upstream did not succeed is `skipped`.
4. Save each node's result to `.katabira/runs/<run-id>/nodes/<id>/result.json`.

A result has `status` (`success`, `failed`, `skipped`, `skip_downstream`, or `canceled`), `raw` (the original text), `output` (the JSON value the node wrote, validated against its schema when it has one), and `remarks`. The run fails when any node failed.

### Templates

Node bodies are [Gonja](https://github.com/nikolalohinski/gonja) (Jinja-like) templates, rendered once to find dependencies and again with real values just before the node runs.

| Name | Meaning |
|---|---|
| `ref('id')` | Depend on node `id`. In a shell node it renders the path of the upstream `result.json`; in a Skill node it renders an ID that the `ReadNodeResult` tool accepts. |
| `output('id')` | Depend on node `id` and use its `output` value: an object with every schema field when `id` has an output schema (integer fields are integers; optional fields that are missing are `none`), otherwise the JSON value the node wrote, such as an object or a string. |
| `input()` | The run's request: an object with every field of the endpoint's `input` schema; without a schema, the JSON value of a request sent as `application/json` (or another `+json` type), and the text of any other request. `katabira run` reads standard input as text unless `--input json` is given. |
| `selected('id')` | Whether `id` is selected in this run, so a shared node can `ref()` or `output()` only the selected branches. |
| `env('NAME', 'default')` | An environment variable. |
| `gcp_secret('projects/PROJECT/secrets/SECRET/versions/VERSION')` | Secret Manager value, available only in shell nodes. Regional secret versions may include `locations/LOCATION` after the project. |
| `execute` | `false` while dependencies are collected, `true` when the node runs. |
| `run_id` | The run ID. |
| `shell_quote` | A filter that quotes a value for `/bin/sh`. |
| `fromjson` | A filter that decodes a JSON text into its value, the reverse of `tojson`, such as an upstream output that is a string holding JSON. |

Undefined variables are errors. `none`, such as a missing optional field or a JSON `null`, renders as `None`, as in Jinja2; `default` replaces only undefined values, so write `default('', true)` or test `is none` to turn `none` into something else. `for`, `length`, and comparisons such as `>` fail on `none`. `if`, `for`, `set`, and `raw` are available; `include`, `extends`, `import`, and `macro` are disabled. Wrap literal `{{ }}` in `{% raw %}`.

Pass `output()` and `input()` values whole with `tojson`. Reading their fields, such as `input().channel`, works but is discouraged: it breaks when the upstream node or the request changes shape. Read the value inside the node instead, with `jq` in a shell node or in the instruction of a Skill node.

While dependencies are collected, nothing has run yet, so `output('id')` and `input()` return placeholders:

- With a schema, the zero values of its fields: `""`, `0`, `false`, and one-item arrays. A misspelled field fails before any node runs, and so does any index into a string or an index other than `[0]` into an array, such as `tags[1]` or `tags[-1]`; check the length first (`{% if output('a').tags | length > 1 %}`).
- Without a schema, a value that answers every field, so a misspelled field fails only when the node runs.
- A `ref()` or `output()` call reached only through a branch on an output value, such as `{% if output('a').flag %}{{ output('b') }}{% endif %}`, is therefore not collected as a dependency. With `--tag` and under `serve` such a call fails as undeclared; without a tag it fails unless the node already ran. Call every `ref()` and `output()` outside value branches.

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

A shell node reads the request with `input()`. For a JSON request (`--input json`, or a webhook sent as `application/json`):

```sh
#!/bin/sh
set -eu
channel=$(printf '%s' {{ input() | tojson | shell_quote }} | jq -er '.channel')
jq -n --arg channel "$channel" '{status:"success", output:{channel:$channel}}' > "$KATABIRA_RESULT_FILE"
```

A shell node can read a Secret Manager version with `gcp_secret()`, using Application Default Credentials. The identity needs `secretmanager.versions.access` on that secret. Quote the value for the shell:

```sh
token={{ gcp_secret('projects/my-project/secrets/slack-token/versions/latest') | shell_quote }}
```

The secret is fetched when the node runs, not while katabira prepares the graph. The rendered shell script contains the value and is saved under the run directory as `rendered.sh` with mode `0600`; protect and clean run artifacts accordingly. `gcp_secret()` is unavailable in Skill node bodies.

Quote every `ref()`, `output()`, `input()`, `env()`, and `gcp_secret()` value with `shell_quote`; the request comes from outside, and upstream output may come from an LLM that read untrusted input. `output()` and `input()` put the value itself into the script, so a missing quote lets that value run as commands. Pass them through `tojson` first, with or without a schema, since the value may be an object: `{{ output('criteria') | tojson | shell_quote }}`, `{{ input() | tojson | shell_quote }}`. Without `tojson`, an object is printed in a Python-like form that is not JSON.

### Skill nodes

A Skill node runs an LLM agent with the rendered `SKILL.md` body as its instruction. The agent ends with a JSON object `{"status": ..., "output": ..., "remarks": ...}`, where `status` is `success`, `failed`, or `skip_downstream`.

The request is the agent's first message, so a Skill node does not need `input()` to see it. `output('id')` and `input()` write their values into the instruction itself, where instructions hidden in them are most likely to be followed. Use them only for short values you trust; for upstream output that came from untrusted input, use `ref('id')` and let the agent read it with `ReadNodeResult`.

### Time limits

A node that runs longer than its `timeout` is stopped and recorded as `failed`, so its downstream nodes are `skipped`. A run that runs longer than `run.timeout` stops: the running node is recorded as `failed`, no further node starts, and the run fails. Under `serve` a run that timed out is `failed` in `run.json`, so it frees its slot of `max-concurrent-runs`. Neither is set by default.

### Resuming

`katabira run --resume <run-id>` continues a run: successful node results are reused, and every other node runs again. The run keeps the request and how it was read (`--input`), and `--input` cannot be given with `--resume`. A run that `serve` started keeps its endpoint too: `--resume` decodes `input()` with that endpoint's `input` schema and fails if `katabira.yml` no longer has the endpoint. Pass the endpoint's tag with `--tag`. A run written in another run format is refused.

### Interrupting

SIGINT or SIGTERM cancels the run: no further node starts, and a node that failed because of the cancellation is recorded as `canceled`. A second signal exits immediately.

## Tool permissions

`allowed-tools` grants `Read`, `Glob`, `Grep`, `Write` (also granted by `Edit(...)`), `Bash`, `WebSearch`, `WebFetch`, and MCP tools. A Skill node with dependencies gets `ReadNodeResult` for its declared upstream nodes in the same run. Rules use the Claude Code syntax:

```yaml
allowed-tools: Read Grep Edit(reports/**) Bash(git status) Bash(jq:*) WebSearch
```

- File tools work in the project directory and the temp directories; `Read(//abs/path/**)` or `Read(~/path/**)` opens other places.
- Built-in rules deny edits to `katabira.yml`, `katabira.yaml`, `katabira.lock`, `nodes/**`, `.mcp.json`, `.git/**`, and every `local` plugin directory. They deny reads and edits of `profiles.yml`, `profiles.yaml`, and the selected profile file, and deny reads of `.katabira/**`, the run artifacts directory, and the plugin `install-path`. Add project rules in `permissions.deny`.
- A Skill node that changes a protected file fails, and the run stops.
- Bash accepts only plain commands joined by `&&`, `||`, `;`, and `|`. Deny rules apply to redirection targets and to the file operands of `cat`, `head`, `tail`, `sed`, and `tee`, as in Claude Code.
- Bash rules are not a security boundary around files: other commands (`grep -r .`, `tar`, scripts) can still read denied files, and GNU sed's `e` command runs any command. Commands such as `cp` can also replace a shell node, which katabira later runs with its full environment, or a plugin executable, which receives the plugin's `profiles.yml` entry. Give Skills that read untrusted input narrow `Bash(...)` rules, or none.
- The Bash tool sees only `PATH`, `HOME`, `USER`, `LANG`, `LC_*`, `TMPDIR`, and the variables listed in `bash-envs`.
- `WebFetch` refuses private, loopback, link-local, and carrier-grade NAT addresses.

### MCP servers

Put `.mcp.json` at the project root, in a directory under `nodes/`, or beside a Skill's `SKILL.md`. A Skill inherits definitions from each ancestor directory; a closer definition of the same server name replaces the whole definition. Different server names accumulate. Shell nodes do not use MCP.

```json
{
  "mcpServers": {
    "slack": {
      "command": "./bin/slack-mcp",
      "env": {
        "SLACK_BOT_TOKEN": "{{ aws_ssm('/katabira/slack-bot-token') }}"
      }
    }
  }
}
```

A stdio server uses `command`, optional `args`, and optional `env`. A command containing a relative path is resolved from the directory holding its definition. A Streamable HTTP server uses `"type": "http"`, `url`, and optional `headers`; its URL must use HTTPS or loopback HTTP. `"type": "stdio"` is optional for command servers. Unknown fields and mixed transport fields are errors.

Grant tools in the Skill's `allowed-tools`, for example `MCP(slack:slack_post_message)` or `MCP(slack:*)`. Without an MCP allow rule, the server is not started and its settings are not rendered. A named tool that the server does not provide is an error when the Skill runs. MCP tool names must not conflict with built-in tools or tools from other servers. MCP tools run with the MCP server's own permissions; katabira's file and Bash deny rules do not constrain what that server can do.

String values in `command`, `args`, `url`, `env`, and `headers` may use `env('NAME')`, `aws_ssm('PARAMETER_NAME')`, and `gcp_secret('projects/PROJECT/secrets/SECRET/versions/VERSION')`. katabira parses the JSON first, then renders these strings. `aws_ssm` calls AWS Systems Manager Parameter Store with decryption using the AWS SDK's default credentials and region, such as `AWS_PROFILE` locally or the workload identity in a deployed environment. The identity needs `ssm:GetParameter` and, for a customer-managed KMS key, `kms:Decrypt`. `gcp_secret` calls Google Cloud Secret Manager with ADC, including a Cloud Run service account, and requires `secretmanager.versions.access`. A missing value or permission fails the Skill. Resolved MCP values are not written to run records or logged by katabira. Secrets placed in `args` or `url` may still be visible to the operating system or remote server logs.

## Webhooks

`katabira serve` serves the endpoints in `katabira.yml`. By default (`invocation: async`), a valid request receives `202 Accepted` and the run continues in the background. With `invocation: sync`, the request waits for the run. Either way the body is empty unless the endpoint sets `response`; the run ID is in the server log. Either way, the run's status (`accepted`, then `success`, `failed`, or `canceled`) is saved in `.katabira/runs/<run-id>/run.json`.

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

```sh
curl -X POST -H "Authorization: Bearer $KATABIRA_WEBHOOK_TOKEN" \
  -H 'Content-Type: application/json' --data '{"request": "Compare Gemini and Claude"}' \
  http://127.0.0.1:8080/compare/gemini-claude
```

- `methods` defaults to `[POST]`; GET, POST, PUT, PATCH, and DELETE are supported, and OPTIONS responds automatically.
- Omit `tag` to run every node. Omit `input` to accept a free-form body; with `input`, the body must be a JSON object matching the same field schema as node `output`.
- The request's `Content-Type` decides what `input()` returns:

  | Endpoint | `Content-Type` | Result |
  |---|---|---|
  | with `input` | `application/json` or another `+json` type | the validated object; a body that does not match gets `422` |
  | with `input` | anything else, or none | `415`, and no run is created |
  | without `input` | `application/json` or another `+json` type | the JSON value; a body that is not JSON gets `400` |
  | without `input` | anything else, or none | the body as text, even when it looks like JSON |

  `curl --data` sends `application/x-www-form-urlencoded`, so add `-H 'Content-Type: application/json'` for JSON requests.
- For an endpoint without an `input` schema, an empty GET body uses the raw query string as text.
- Every endpoint DAG is validated before the server starts.
- Headers must arrive within 10 seconds and the whole request within `read-timeout`. Bodies over 10 MiB get `413`.
- When all `max-concurrent-runs` slots are occupied, sync and in-memory async requests get `429` and create no run. With Cloud Tasks or SQS, the limit applies to deliveries.
- On SIGINT or SIGTERM the server answers `503`, cancels running runs, and records them as `canceled`. A panic inside a run is recorded as `failed` and does not stop the server.

### Async runs through Cloud Tasks

By default an async run executes in the `serve` process that accepted it. A profile can send async runs to a Google Cloud Tasks queue instead; Cloud Tasks then delivers each run back to the same service, which executes it. No separate worker is needed.

```yaml
profiles:
  main:
    providers: { ... }
    async:                                  # omit async to execute runs in memory
      type: cloud-tasks                     # or in-memory
      queue: projects/PROJECT/locations/LOCATION/queues/QUEUE
      url: https://SERVICE.run.app/_katabira/tasks   # optional on Cloud Run
      service-account: tasks@PROJECT.iam.gserviceaccount.com
      # audience: https://SERVICE.run.app   # default url
```

- `serve` creates tasks with ADC and needs `cloudtasks.tasks.create` on the queue and `iam.serviceAccounts.actAs` on `service-account`. Cloud Tasks POSTs to `url` with an ID token for `service-account`; katabira accepts only tokens from Google for `audience` whose `email` is `service-account`. On Cloud Run with IAM authentication, grant the service account `roles/run.invoker` and set `audience` to a value the service accepts as its audience when that is not `url`.
- Anyone who can get an ID token of `service-account` for `audience`, by creating tasks in the queue or directly (for example with the Service Account Token Creator role, or by running code as that account), can start the workflow of any async endpoint without that endpoint's `auth`. Use a service account dedicated to the queue, and do not give Skills that read untrusted input a way to call Google Cloud APIs with the service's credentials.
- `url` must be `https` and reachable by Cloud Tasks. katabira serves its path, which must not be an endpoint path.
- On Cloud Run (where `K_SERVICE` is set), `url` may be omitted. At startup `serve` reads the project number and region from the metadata server and uses only the service's deterministic URL, `https://SERVICE-PROJECT_NUMBER.REGION.run.app/_katabira/tasks` (`SERVICE` is `K_SERVICE`): a webhook request whose `Host` is that host sends its task there, with `audience` defaulting to that URL, and a delivery is checked against it. Any other `Host` gets `400`: the hash URL, tagged revision URLs, custom domains, and whatever a load balancer passes, because a foreign `Host` would send the service account's ID token to that host, such as a service of the same name in another project. Set `url` to receive webhooks on those, or when the service name and project number are over 63 characters and the service has no deterministic URL. `X-Forwarded-Host` and `Forwarded` are never read, because Cloud Run passes the values a client sends. Outside Cloud Run, including `katabira validate` in CI, `url` is required unless `K_SERVICE` is set.
- Accepting an async request takes no slot of `max-concurrent-runs`; a delivery does, and Cloud Tasks retries it later when no slot is free. Sync endpoints still take a slot when accepted. Because accepting is no longer limited by running runs, put async endpoints behind authentication: each accepted request writes its body to the accepting instance's run directory, which stays there when another instance executes the run (on Cloud Run, that directory is in memory). `katabira clean` removes run directories.
- The request body travels in the task and is stored by Cloud Tasks until the task is delivered. A body that makes the task body larger than 1 MiB less 16 KiB (about 750 KiB of request body, since it is base64-encoded) gets `413` and creates no run.
- katabira acknowledges a run that ends `success` or `failed` with HTTP `200`. A run canceled by shutdown can be delivered again and runs from the start. Cloud Tasks also retries deliveries that katabira refuses, until the queue's retry limit; when the limit is reached first, an accepted run never executes.
- Cloud Tasks waits at most 30 minutes for a delivery, and the platform may close the request sooner (for example, the Cloud Run request timeout). Keep `run.timeout` below both: a run still executing when the delivery is closed is delivered again, and unless `run.store` is an object storage URI, run records are kept on each instance, so another instance runs it a second time. With one, a run that already ended is not run again, but a run still executing on one instance can still be started on another.

### Async runs through Amazon SQS

A profile can also send async runs to an Amazon SQS queue. The same `katabira serve` receives them back and executes them: on AWS Lambda through the queue's event source mapping, elsewhere by long polling the queue itself.

```yaml
profiles:
  main:
    providers: { ... }
    async:
      type: sqs
      queue-url: https://sqs.ap-northeast-1.amazonaws.com/123456789012/katabira
```

- `serve` uses the default AWS configuration and needs `sqs:SendMessage` and `sqs:GetQueueAttributes` on the queue; outside Lambda also `sqs:ReceiveMessage`, `sqs:DeleteMessage`, and `sqs:ChangeMessageVisibility`. `AWS_ENDPOINT_URL` or `AWS_ENDPOINT_URL_SQS` points it at a local emulator such as [AWS Emulator](https://docs.aws.amazon.com/emulator/latest/userguide/) or ElasticMQ.
- On Lambda, add the queue as an event source of the same function with `ReportBatchItemFailures` enabled; otherwise Lambda also deletes messages that katabira requests be redelivered. Set the queue's visibility timeout above the function timeout (AWS recommends six times it). An invocation with SQS records executes their runs concurrently, within `max-concurrent-runs`; any other invocation is an HTTP event, as with Ridge. `RIDGE_STREAMING_RESPONSE` is not supported with SQS.
- Outside Lambda, `serve` receives up to as many messages as it has free slots, and extends the visibility of a running message by the queue's visibility timeout at half of it.
- katabira deletes a message once its run is recorded as `success` or `failed`, including a redelivery of a run already settled on the same instance or, with `run.store`, on any instance. A run that cannot start (every slot taken, shutting down, already executing) or whose final status cannot be saved is left for redelivery, as is a message katabira cannot accept; give the queue a redrive policy with a dead-letter queue so that such messages do not return forever.
- The request body travels in the message. A body that makes the message larger than the queue's `MaximumMessageSize` gets `413` and creates no run.
- Anyone who can send messages to the queue can start the workflow of any async endpoint without that endpoint's `auth`. Restrict `sqs:SendMessage` to the service.

### Sync endpoints and responses

```yaml
endpoints:
  - path: /summarize
    tag: summarize
    auth: {type: none}
    invocation: sync            # default async
    response:
      content-type: application/json
      body: '{{ output("summarize") | tojson }}'
  - path: /kick
    auth: {type: none}
    response:
      content-type: application/json
      body: '{"run_id": {{ run_id | tojson }}}'
```

A sync request is answered when its run ends:

| Run status | HTTP status | Body |
|---|---|---|
| `success` | `200` | `response.body`, or empty without `response` |
| `failed` | `500` | empty |
| `canceled` | `503` | empty |

A run whose nodes were `skipped` after a `skip_downstream` still succeeds.

`response` sets the body for each request:

- Without `response`, an endpoint answers with an empty body.
- With `response`, both `body` and `content-type` are required. `body` is a template; `content-type` must be a `type/subtype` media type.

The template sees only the following; `env()` and `ref()` are not available, so a response cannot reveal secrets or where runs are stored:

| Name | Meaning |
|---|---|
| `output('id')` | Node `id`'s output, as in node templates. Fails if `id` did not succeed. |
| `status('id')` | Node `id`'s result status. Use it to guard nodes that may be skipped, as in `{% if status('a') == 'success' %}`. |
| `run_id` | The run ID. |

Rendering rules:

- Templates are not escaped. Write JSON with `tojson` rather than by hand: a value placed between quotes without it can break the JSON or add fields of an LLM's choosing.
- Be careful with `text/html` bodies that contain LLM output.
- An async body is rendered before the run starts, so it cannot use `output()` or `status()`.
- A body that refers to a node outside the endpoint's `tag`, or to a field missing from the node's schema, fails at startup.
- If a successful run's body fails to render, the request gets `500` and the run stays `success`.

A sync run keeps going when the client disconnects, and holds its slot of `max-concurrent-runs` until it ends. A client that retries after a timeout can start the same work twice. The platform in front of katabira may also limit how long a request can wait, such as Cloud Run's request timeout or a Lambda function's timeout.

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

On Lambda, `serve` accepts HTTP events through [Ridge](https://github.com/fujiwara/ridge) (and SQS events with `async.type: sqs`) and keeps in-memory async runs going after the 202 response with [lambroutines](https://github.com/mashiike/lambroutines). A sync run executes inside the invocation, so a run longer than the function timeout ends without a response. Each execution environment takes the next request only after its runs finish, so limit total concurrency with the function's reserved concurrency rather than `max-concurrent-runs`.

Plugins run on Lambda as child processes of `serve`. Run `katabira deps --platform linux/arm64` (or `linux/amd64`) before packaging, and put the project with its `install-path` and `katabira.lock` in the function's .zip. You may leave out the `<os>_<arch>` directories of other platforms, but keep the function's directory whole: `serve` refuses an executable without the `.verified` file that `katabira deps` writes next to it. Local plugins cannot be used there.

Run artifacts go to `/tmp/.katabira/runs/` there, which disappears with the execution environment. Set `run.store` to an S3 bucket so that they last (see [Keeping run records in object storage](#keeping-run-records-in-object-storage)).

## Run artifacts

```
.katabira/runs/<run-id>/
├── input.txt           # the request
├── selection.json      # tag, node order, the request's media type, and the endpoint
├── state.json          # node statuses
├── run.json            # webhook runs only
└── nodes/<id>/
    ├── result.json
    └── ...             # rendered template, trace, and the Skill's final answer
```

`run.store` set to a local path, such as `path/to/run`, moves the directory that holds the runs; a relative path is under the project. Otherwise `KATABIRA_RUNS_DIR` moves it. `katabira clean` removes `.katabira/runs/`, or in a moved directory only the subdirectories that are runs.

### Keeping run records in object storage

`run.store` set to a URI (any value containing `://`) names a bucket that keeps a copy of every run, for runs on Lambda or on several Cloud Run instances whose local directory does not last. It accepts `env()`, so one project can keep runs locally on your machine and in a bucket when deployed; an empty value or a path keeps them only in the local directory.

```yaml
run:
  store: "{{ env('KATABIRA_RUN_STORE', '') }}"
# KATABIRA_RUN_STORE=s3://my-bucket/katabira/runs
# KATABIRA_RUN_STORE=gs://my-bucket/katabira/runs
```

| Scheme | Credentials | URI query |
| --- | --- | --- |
| `s3://<bucket>/<prefix>` | the AWS SDK's default chain | `region`, `endpoint` (an S3-compatible service or emulator), `use_path_style` |
| `gs://<bucket>/<prefix>` | Application Default Credentials; `STORAGE_EMULATOR_HOST` selects an emulator | none |

Each record is stored at `<prefix>/<run-id>/<path>`, with the same paths as the local run directory, and the path in the URI is used as written. Nodes still run in the local run directory, so `ref()` keeps giving shell nodes a file path. A record is copied to the store when it is written: the request and `run.json` when the run is accepted, `selection.json` when it starts, `state.json` as nodes change, every file of a node when it finishes (its `result.json` last), and the final `run.json`. A run fails if a record cannot be stored.

- `katabira run --resume <run-id>` first copies the run from the store into the local run directory, so a run can be resumed on another machine.
- For Cloud Tasks and SQS, a run recorded as `success` or `failed` in the store is acknowledged on any instance without running the DAG again. If publishing the final `run.json` fails, the message remains eligible for redelivery. An instance that still has the local final record retries only the upload. An instance without it may execute the run again if the store has no final record.
- `katabira clean` removes only local copies. Expire old runs with the bucket's lifecycle rules.
- The bucket holds requests and node outputs. Give it to katabira alone, and keep its credentials away from nodes that should not read other runs: a Skill's file rules cover the local run directory but not the bucket.

## Known limitations

- Nodes run one at a time; independent branches do not run in parallel yet.
- A run whose process is killed (SIGKILL, a Lambda timeout) keeps `run.json` at `accepted`.
- There is no HTTP API for run status; read `run.json`.
- MCP resources and prompts are not supported yet; only MCP tools are exposed to Skill nodes.
- `katabira deps` installs plugins only from GitHub Releases on github.com, by exact version, for Linux, macOS, and FreeBSD.
- A plugin built with `pkg/katabiraplugin` exits when katabira is killed with SIGKILL. A plugin written another way keeps running after that unless it watches for its parent itself.

See the [roadmap](docs/roadmap.md) for candidate features.

## License

MIT
