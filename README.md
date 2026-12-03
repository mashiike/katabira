# katabira

katabira is a CLI that runs a workflow of LLM agent skills and shell scripts as a DAG.

## Features

- Each node is a `SKILL.md` (an LLM agent) or a `*.sh` script under `nodes/`.
- Nodes depend on each other through `{{ ref('node') }}` in their templates.
- Tools available to a skill are declared with `allowed-tools`, following the [Agent Skills](https://agentskills.io/specification) specification.
- Every run keeps its inputs, node results, and traces under `.katabira/runs/`.

## Quick start

```sh
katabira init my-project
katabira graph --project my-project
echo 'Compare these LLMs' | katabira run --project my-project
```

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
