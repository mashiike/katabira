# katabira

katabira is a CLI that runs a workflow of LLM agent skills and shell scripts as a DAG.

## Features

- Each node is a `SKILL.md` (an LLM agent) or a `*.sh` script under `nodes/`.
- Nodes depend on each other through `{{ ref('node') }}` in their templates.
- Tools available to a skill are declared with `allowed-tools`, following the [Agent Skills](https://agentskills.io/specification) specification. Read and Edit deny rules also cover `cat`, `head`, `tail`, `sed`, and `tee` in Bash, as in Claude Code, but Bash rules are not a security boundary: other commands can still read denied files, so give Skills that handle untrusted input narrow `Bash(...)` rules.
- Every run keeps its inputs, node results, and traces under `.katabira/runs/`.
- A node can carry multiple tags; `run --tag` and webhook endpoints select nodes by tag.

## Quick start

```sh
katabira init my-project
katabira graph --project my-project
echo 'Compare these LLMs' | katabira run --project my-project
echo 'Compare Gemini and Claude' | katabira run --project my-project --tag gemini-claude
export KATABIRA_WEBHOOK_TOKEN=$(openssl rand -hex 32)
katabira serve --project my-project --listen 127.0.0.1:8080
curl -X POST -H "Authorization: Bearer $KATABIRA_WEBHOOK_TOKEN" \
  --data 'Compare Gemini and Claude' http://127.0.0.1:8080/compare/gemini-claude
```

`init` creates three webhook endpoints: `/compare/gemini-claude`, `/compare/gemini-gpt`, and `/compare/claude-gpt`. They require the bearer token in `KATABIRA_WEBHOOK_TOKEN`. Send a POST request with a free-form body. A valid request receives `202 Accepted` and a `run_id`; the workflow continues in the background. The run status is saved in `.katabira/runs/<run-id>/run.json`.

Endpoints are configured in `katabira.yml`:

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
```

`methods` defaults to `[POST]`; supported methods are GET, POST, PUT, PATCH, and DELETE. OPTIONS responds automatically. Omit `tag` to run every node. Omit `input` to accept an unvalidated request body. When `input` is present, the body must be a JSON object satisfying the same field schema used by node `output`. All endpoint DAGs are validated before the server starts.

A `serve` process runs at most 10 workflows at once. Set `serve.max-concurrent-runs` in `katabira.yml` to change the limit; requests beyond it receive `429 Too Many Requests` and no run is created. On AWS Lambda each execution environment takes the next request only after its runs finish, so limit total concurrency with the function's reserved concurrency instead:

```yaml
serve:
  max-concurrent-runs: 4
  read-timeout: 30s   # time allowed to read a whole request, including its body
```

Request headers must arrive within 10 seconds, and the whole request within `serve.read-timeout` (default `30s`); slower requests are dropped. Request bodies are limited to 10 MiB (`413` beyond that).

On SIGINT or SIGTERM, `serve` stops accepting requests (`503`) and cancels the runs in progress; their `run.json` status becomes `canceled`. A second signal exits immediately.

Every endpoint must declare `auth`. Values may use `env()`. Requests that fail authentication receive `401` before the body is read; OPTIONS is not authenticated.

| `type` | Settings | Request |
|---|---|---|
| `bearer` | `token` | `Authorization: Bearer <token>` |
| `basic` | `username`, `password` | HTTP Basic credentials |
| `oidc` | `issuer`, `audience`, `claims` | `Authorization: Bearer <ID token>` signed by the issuer for the audience, with every listed claim equal to the configured string |
| `none` | | Accepts every request. Use it only when something in front of katabira authenticates, such as a Lambda function URL with IAM auth. |

`oidc` requires at least one claim other than `iss`, `aud`, `exp`, `iat`, and `nbf`, because issuers such as GitHub Actions issue tokens for any audience to any repository. List enough claims to name the caller, such as the repository and the branch:

```yaml
    auth:
      type: oidc
      issuer: https://token.actions.githubusercontent.com
      audience: katabira
      claims:
        repository: my-org/my-repo
        ref: refs/heads/main
```

The issuer is discovered on the first request. While discovery has not succeeded, the endpoint answers `503` with `Retry-After`; after a failure it waits 30 seconds before trying again. `type` itself cannot use `env()`.

Tags can be added through `nodes: +tags` in `katabira.yml`, `config.tags` in a node schema file, or a Skill's frontmatter.

A `SKILL.md` frontmatter follows the [Agent Skills specification](https://agentskills.io/specification): only its top-level fields are accepted, and katabira's own settings go under `metadata`, whose values are strings. Lists are space-separated:

```yaml
metadata:
  provider: bedrock
  model: global.anthropic.claude-sonnet-5-5
  tags: "gemini-claude gemini-gpt"
  bash-envs: "GH_TOKEN"
```

On AWS Lambda, `serve` uses Ridge to accept HTTP events and lambroutines to keep background execution active after the 202 response. Run artifacts default to `/tmp/.katabira/runs/` there. Set `KATABIRA_RUNS_DIR` to a writable directory to change the artifact location. Lambda's `/tmp` is ephemeral; use persistent storage if run artifacts must survive execution-environment recycling. Node writes outside the run directory also need a writable destination.

## Project layout

```
my-project/
├── katabira.yml      # project config
├── profiles.yml      # provider credentials and defaults
└── nodes/
    └── sample/
        ├── schema.yml        # node output schemas and config
        ├── criteria/SKILL.md
        └── prepare-report.sh
```

## License

MIT
