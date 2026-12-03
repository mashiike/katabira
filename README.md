# katabira

katabira is a CLI that runs a workflow of LLM agent skills and shell scripts as a DAG.

## Features

- Each node is a `SKILL.md` (an LLM agent) or a `*.sh` script under `nodes/`.
- Nodes depend on each other through `{{ ref('node') }}` in their templates.
- Tools available to a skill are declared with `allowed-tools`, following the [Agent Skills](https://agentskills.io/specification) specification.
- Every run keeps its inputs, node results, and traces under `.katabira/runs/`.
- A node can carry multiple tags; `run --tag` and webhook endpoints select nodes by tag.

## Quick start

```sh
katabira init my-project
katabira graph --project my-project
echo 'Compare these LLMs' | katabira run --project my-project
echo 'Compare Gemini and Claude' | katabira run --project my-project --tag gemini-claude
katabira serve --project my-project --listen 127.0.0.1:8080
```

`init` creates three webhook endpoints: `/compare/gemini-claude`, `/compare/gemini-gpt`, and `/compare/claude-gpt`. Send a POST request with a free-form body. A valid request receives `202 Accepted` and a `run_id`; the workflow continues in the background. The run status is saved in `.katabira/runs/<run-id>/run.json`.

Endpoints are configured in `katabira.yml`:

```yaml
endpoints:
  - path: /compare/gemini-claude
    methods: [POST, PATCH]
    tag: gemini-claude
    input:
      - {name: request, type: string}
```

`methods` defaults to `[POST]`; supported methods are GET, POST, PUT, PATCH, and DELETE. OPTIONS responds automatically. Omit `tag` to run every node. Omit `input` to accept an unvalidated request body. When `input` is present, the body must be a JSON object satisfying the same field schema used by node `output`. All endpoint DAGs are validated before the server starts.

Tags can be added through `nodes: +tags` in `katabira.yml`, `config.tags` in a node schema file, or a Skill's frontmatter. The Skill form is a space-separated string to comply with the Agent Skills `metadata` field:

```yaml
metadata:
  tags: "gemini-claude gemini-gpt"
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
