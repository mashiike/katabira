# Working on katabira

## Where things are written

| File | What belongs there |
| --- | --- |
| [README.md](README.md) | English user guide with installation, command examples, and configuration reference. |
| [AGENTS.md](AGENTS.md) | English repository rules and examples of mistakes to avoid when changing katabira. |
| [GLOSSARY.md](GLOSSARY.md) | Project terms in English and Japanese, with short definitions and names to avoid. |
| [docs/design.md](docs/design.md) | Accepted specifications in Japanese. |
| [docs/adr/](docs/adr/) | Decisions that had real alternatives, would be expensive to reverse, and need context for a new reader. |
| [docs/open-questions.md](docs/open-questions.md) | Unresolved questions, why they matter, and the design sections they affect. |
| [docs/roadmap.md](docs/roadmap.md) | Release scope, delivery status, and candidate features. |

Put settled behavior in the design and remove the resolved question from the open-questions file. When a decision meets the ADR criteria, record its rationale, significant alternatives, and consequences in a numbered `NNNN-slug.md` file. Update an ADR for a decision still awaiting release. For a released decision, write a successor ADR and mark the original as superseded. Link roadmap entries to their design or open question.

Keep work notes, discussion transcripts, attribution markers, dated decision logs, and agent-specific settings in local agent storage outside the committed project documentation. The release process owns [CHANGELOG.md](CHANGELOG.md).

Before editing GLOSSARY.md or anything under docs/, including as part of a code change, read [update-project-docs](.agents/skills/update-project-docs/SKILL.md). Use [audit-project-docs](.agents/skills/audit-project-docs/SKILL.md) for a review or cleanup of the documentation as a whole.

## Check the contract before changing behavior

Use the design to establish intended behavior. Check code and tests when describing what a release supports. If they disagree and the intended behavior is unclear, resolve the discrepancy before changing the contract.

- A run selects its DAG before executing any nodes. For example, putting `ref('b')` only inside a branch on `output('a').flag` can hide the dependency during preparation. When changing template logic, check both passes and preserve the difference between `ref()` (a result reference) and `output()` (its typed value). A missing optional field is a defined `none` value. Check the template's handling of `none` and assert katabira's error context in tests because Gonja's undefined-variable error can omit the variable name.
- `run-format-version` covers the entire run directory. A change to `result.json` is a run format change even if `selection.json` stays the same. Bump it only on explicit request while the format is v0. From v1 onward, bump it whenever the set or layout of saved files or their shape changes. See [Run records and resume](docs/design.md#実行記録と再開).
- Treat file and Bash rule changes as security boundary changes. For example, an Edit deny on `nodes/**` does not sandbox an allowed command that writes files itself. Keep deny checks in the file and redirection paths, and account for the authority of Bash and MCP tools that a Skill may invoke. Fix findings that break katabira regardless of configuration. If the answer depends on project policy, expose a setting with a safe default. See [Tool permissions](docs/design.md#ツール権限).
- Keep the Cloud Tasks delivery URL and token audience tied to the service's verified host when `async.url` is omitted. A proxy's forwarded host is client-controlled. See [Cloud Tasks delivery](docs/design.md#cloud-tasks-での非同期実行).
- Keep run timeout, cancellation, and orderly completion distinct. A timeout fails the run. A client disconnect alone does not cancel a synchronous webhook run. See [Timeouts and cancellation](docs/design.md#タイムアウトとキャンセル).

## Working in the Go repository

- Keep `Run` as the only exported identifier in the root package. Keep signal handling in [cmd/katabira/main.go](cmd/katabira/main.go).
- Keep the checked-in project in [examples/](examples/) synchronized with [sample.go](sample.go). Generated reports under `examples/reports/` stay out of Git. Keep the bundled [project editing skill](skills/katabira-project/SKILL.md) aligned with the CLI it ships with.
- Add built-in providers in `provider_<name>.go` and register the name, aliases, defaults, and constructor in `providerRegistry`. Implement `Model` for every provider. Implement web search and fetch only when the provider supplies them. Providers are shared across runs on the same endpoint. Make them safe for concurrent use, use `io.Closer` for acquired resources, and keep values across the provider interface serializable for gRPC.
- Add endpoint authenticators in `auth_<type>.go` and register them in `authRegistry`. Use `secretsEqual` for shared secrets and keep the auth type literal.
- Keep the protobuf source filename specific so it has a unique name in the global registry. Regenerate plugin bindings with `go generate ./pkg/katabiraplugin/pluginpb` and raise `katabiraplugin.ProtocolVersion` for incompatible wire changes.
- Use `log/slog` for JSON logs on stderr. Log failures at Warn or Error.
- Keep changes scoped to the request. Check `git status` before editing or committing and preserve changes made by others. Use well-known dependencies and explain why a new one is needed.

## Verification

Run these checks before reporting a change as complete.

```sh
go vet ./...
gofmt -l .
go test ./...
golangci-lint run
```

- Tests use the generated `llm_mock_test.go` and need no provider credentials. Regenerate it using the directive in [agent.go](agent.go).
- Use `katabira validate` to check project and endpoint preparation. For a local end-to-end smoke test without credentials, use a shell-only project with `echo hi | go run ./cmd/katabira run --project <dir>`.
- Report any verification you could not run, including a real LLM run when provider credentials are unavailable.

## Commit messages and pull requests

Use English for commit messages and pull request titles and descriptions. Commit or push only when asked, and stage files by explicit path.
