# AGENTS.md

Guidance for coding agents (Codex, Claude Code, and others) working on katabira.

## What katabira is

katabira is a Go CLI that runs a workflow as a DAG of nodes:

- Skill nodes: `nodes/**/SKILL.md`, run as LLM agents with Google ADK.
- Shell nodes: `nodes/**/*.sh`, run with `/bin/sh`.

The code lives in the root package `katabira`, which exports only `Run` (the whole command line). `cmd/katabira/main.go` sets up signal handling and calls it; keep other identifiers unexported.

Nodes depend on each other through `{{ ref('id') }}` in their templates. Each run writes its artifacts to `.katabira/runs/<run-id>/`, and each node's result goes to `nodes/<id>/result.json` inside that directory. A result stores text in `raw`. On success, `output` is a validated object when the node declares an output schema and otherwise the JSON value the node wrote, unchanged.

The run's record files (`selection.json`, `state.json`, `nodes/<id>/result.json`, and `run.json` under `serve`) carry `run-format-version` (currently `v0`, the `runFormatVersion` constant in `workflow.go`). `run --resume` refuses a run when `selection.json` is missing, or when `selection.json` or any saved `result.json` has no version or a different one, so a run written in an older format is never reused. A node without `result.json` is run again as before. The version stands for the layout of the whole run directory. While katabira is at v0, raise it only when the user explicitly asks; from v1 on, raise it whenever the files a run writes or their shapes change.

`katabira init` writes a sample project. Its contents come from `sample.go`. `examples/` is a checked-in copy of that sample for reference. Keep its project files synchronized with `sample.go`; generated reports under `examples/reports/` are not tracked.

## Project files a workflow reads

- `katabira.yml` (or `katabira.yaml`; when both exist, `.yml` wins with a warning):
  - `config-version: v0` is required.
  - `name` and `profile` are top-level keys.
  - `nodes:` is a tree. Keys starting with `+` (`+provider`, `+model`, `+bash-envs`, `+tags`, `+timeout`) set config. Other keys name the next directory or node under `nodes/`. An unknown `+` key is an error, and a path that matches no node logs a warning.
  - `endpoints:` lists webhook paths, optional `methods`, an optional `tag`, an optional structured `input` schema, a required `auth`, an optional `invocation` (`async` by default, or `sync`), and an optional `response` (`content-type` and a `body` template). Missing `tag` selects all nodes; missing `input` accepts a free-form body; missing `response` answers with an empty body, and a `response` needs both `body` and `content-type`.
  - `serve.read-timeout` (default `30s`) limits how long `serve` waits to read a whole request, including its body. Header reads are always limited to 10 seconds. Both apply to the local HTTP server; on Lambda each request arrives as one event.
  - `serve.max-concurrent-runs` (default 10) limits how many webhook runs one `serve` process executes at once. A request beyond the limit gets `429` after authentication and input validation, and no run is created; a slot is taken only after the body is read so that a slow client cannot hold one; in-memory runs are not queued, so a Lambda execution environment is not kept alive by waiting work. With Cloud Tasks, accepting an async request takes no slot; each delivery takes one and gets `429` when none is free, which Cloud Tasks retries. On Lambda, lambroutines takes the next invoke only after in-flight runs finish, so this limit does not cap total concurrency there.
  - `run.timeout` (no limit when omitted) is the longest one run may take, under `run` and `serve` alike.
  - `permissions.deny` holds project-wide deny rules.
  - `plugins:` has `install-path` (default `.katabira/plugins`) and `packages`, each with a `name` and either `source` (`github.com/<owner>/<repo>`) and an exact `version`, or `local` (a project directory). Names may not be built-in provider names or aliases. `install-path` and `local` must be directories strictly inside the project.
- `katabira.lock` (written by `katabira deps`): `lock-version: v0`, a `declaration-hash` of the plugins' `name`/`source`/`version`/`local`, and per plugin the checksum file name and every platform's asset with its sha256. Local plugins record only `local`.
- `profiles.yml`: `profiles.<name>.default` (provider and model), `providers` (auth), and an optional `async` that chooses how `serve` executes async runs: `type: in-memory` (the default, also when `async` is missing) or `type: cloud-tasks` (`async_cloud_tasks.go`). `async.type` is read as written, like `auth.type`. Profile values may use `env()` only.
- `nodes/**/*.yml` (schema files): a list of `nodes:` entries with `name`, an optional `config:` (keys without `+`), and an optional `output:`.
  - `output` describes a flat JSON object. Field types are scalars or arrays of scalars.
  - For Skill nodes, the output schema is added to the agent instruction and the final result is validated against it. A Skill node may declare the same field list as JSON in a `json output-schema` code fence in its `SKILL.md` body instead (`splitSkillOutputSchema`); the fence is removed from the instruction, a body may hold one, and a schema file that also gives that node `output:` is an error.
  - For shell nodes, the result is validated against the output schema after the script finishes.
- `SKILL.md` frontmatter follows the Agent Skills specification (https://agentskills.io/specification). Only its top-level fields (`name`, `description`, `license`, `compatibility`, `allowed-tools`, `metadata`) are accepted. katabira's settings are `metadata` keys `provider`, `model`, `bash-envs`, `tags`, and `timeout`; `metadata` values are strings, so lists are space-separated.

## Providers

An LLM service is a `provider` (`provider.go`). Its only required method is `Model`, which returns ADK's `model.LLM`. A provider that can search or read the web also implements `webSearcher` or `webFetcher`; without `webFetcher`, WebFetch uses the generic `fetchWeb`.

- Each provider lives in its own `provider_<name>.go` and is listed in `providerRegistry` with its name, aliases, default `profiles.yml` entry, and build function. Adding a provider means adding that file and one registry line.
- A provider reads only its own `profiles.yml` entry. katabira renders every `env()` in the entry first and passes it as `renderedSettings`; `Decode` rejects keys that the provider's settings type does not have.
- When a project has no `profiles.yml` and neither `--profiles`, `--profile`, nor `katabira.yml` `profile` names one, the built-in profile configures every registered provider with its defaults. `katabira init` writes the same defaults.
- `prepareProject` builds the providers used by the selected Skill nodes before any node runs, so a bad credential stops the run (or `serve` startup) early. One provider is shared by every node of a run and, under `serve`, by every request to the same endpoint, so it must be safe for concurrent use.
- Keep what crosses the `provider` boundary serializable (model names, `model.LLMRequest`/`LLMResponse`, query strings, `webResult`), because plugin providers send them over gRPC as JSON.
- A provider that holds resources implements `io.Closer`; `selectedProfile.closeProviders` calls it when a run ends, when `serve` stops, and when preparation fails.

## Plugins

A plugin is an executable `katabira-plugin-<name>` started with hashicorp/go-plugin over gRPC. Only providers can be plugins so far (`katabiraplugin.ProviderPluginKind`); another extension point would add its own plugin-set key and service.

- `pkg/katabiraplugin` is public: the handshake, the `Provider` interface for plugin authors with `ServeProvider`, and `ProviderConnection` for katabira. `pluginpb/katabira_plugin_v1.proto` is the wire protocol; regenerate with `go generate ./pkg/katabiraplugin/pluginpb` (the file name is also its name in the global protobuf registry, so keep it specific). Model requests and responses travel as JSON of ADK's types, and settings as `renderedSettings.encodeJSON`, sent in `Configure`, which a plugin accepts only once. `ServeProvider` recovers panics per call. Raise `katabiraplugin.ProtocolVersion` when the protocol changes incompatibly.
- `deps.go` resolves GitHub releases into `katabira.lock` and installs executables. Asset names end in `_<GOOS>_<GOARCH>.tar.gz`; exactly one `checksums.txt` or `*_checksums.txt` is required; two assets for one platform are an error. Only the regular file `katabira-plugin-<name>` at the archive root is extracted, into a staging directory that is renamed into place with a `.verified` marker holding the source and asset sha256, so an executable directory exists only with a verified executable. `deps` reinstalls, and `run`/`serve` refuse, an executable directory whose marker does not match `katabira.lock`. The token is sent only to the API host, including across redirects.
- `plugin_host.go` starts plugins from `selectedProfile` registrations (`pluginLaunch`), after `lookupRegistration` finds no built-in provider. It checks the lock's `declaration-hash`, the locked version, the `.verified` marker, and that the executable for `currentPlatform()` is a regular file (`verifiedExecutable`). `serve` refuses local plugins. A plugin gets `bashProcessEnv(nil, ...)` only (`SkipHostEnv`), so credentials reach it only through settings.
- `ServeProvider` exits the plugin when its parent changes, so a plugin built with the package does not outlive a killed katabira. `Run` calls `plugin.CleanupClients` before returning.

## Endpoint authentication

Each endpoint's `auth` builds an `endpointAuthenticator` (`auth.go`) through `authRegistry`: `none`, `bearer`, `basic`, and `oidc`, one file each (`auth_<type>.go`). A missing `auth` is a startup error, so leaving an endpoint open needs an explicit `type: none`.

- `auth` values except `type` are rendered with `env()` at startup through the same `renderedSettings` that providers use, and unknown keys are errors. `type` is read as written so that an environment variable cannot turn an endpoint into `none`.
- The handler authenticates after the path and method checks and before reading the body. Failures return `401` with the authenticator's `WWW-Authenticate` challenge and are logged as `Warn`; errors wrapping `errAuthUnavailable` return `503`.
- Secrets are compared with `secretsEqual` (constant time, including length).
- `oidc` uses `github.com/coreos/go-oidc/v3` with a 10 second HTTP timeout. `claims` must include one claim other than `iss`, `aud`, `exp`, `iat`, and `nbf`; values are compared as strings. The issuer is discovered on the first request without holding a lock over the network call: requests during discovery, and for 30 seconds after a failed discovery, get `503` with `Retry-After`. A failure to fetch keys after discovery is a verification failure (`401`).

## Node config precedence

From strongest to weakest:

1. `SKILL.md` frontmatter
2. the schema file's `config:`
3. `katabira.yml` `nodes:` (deeper levels win)
4. the profile's `default`

`provider`, `model`, and `timeout` take the strongest value that is set. `bash-envs` and `tags` are combined from all layers. A Skill node must end with both a provider and a model. The merge lives in `resolveNodeConfigsFor` (`node_config.go`).

## Templates

Node bodies are rendered with Gonja (`template.go`):

- Two passes: parse (`execute` is false) records `ref()` calls as dependencies; execute (`execute` is true) renders again with real values.
- Variables: `env`, `ref`, `output`, `input`, `selected`, `execute`, `run_id`. Shell nodes also have `gcp_secret('projects/.../secrets/.../versions/...')`; Skill nodes do not. A rendered shell script containing a secret is saved in the run directory with mode `0600`.
- `ref('id')` renders where node `id`'s result is stored; `output('id')` returns the result's `output` value. Both declare a dependency. With a schema, `output` is an object with every schema field (integers as `int64`, missing optional fields as `none`; `decodeOutputValue`); while dependencies are collected and at `serve` startup it holds zero values instead (`outputPlaceholder`), so indexing past `[0]` fails while preparing. A panic inside Gonja (such as `%` by zero) is returned as a render error by `renderTemplate`. A `ref()` or `output()` reached only through a branch on an output value is therefore not collected. Without a schema, `output` is the JSON value the node wrote (`decodeJSONValue`: integers within `int64` as `int64`, other numbers as `json.Number`) and its placeholder is `unknownShapePlaceholder`, which answers every field, so a misspelled field fails only when the node runs. Reading fields of `output()` and `input()` is allowed but officially discouraged because it is fragile; templates should pass values whole with `tojson`.
- `input()` returns the run's request (`decodeInputValue` in `run_input.go`): with an endpoint `input` schema, an object decoded like a schema output; otherwise the JSON value when the request's media type is `application/json` or `application/*+json`, and the text for any other media type or none. `serve` takes the media type from `Content-Type`, answers `415` when an endpoint with `input` gets a non-JSON type and `400` when an endpoint without one gets invalid JSON labeled as JSON. `run` takes it from `--input text|json` (`text` by default; `json` means `application/json`) and refuses invalid JSON before creating the run. The media type is saved as `input-media-type` in `selection.json`, and a run that `serve` started also saves its endpoint path as `endpoint`; `--resume` reuses both (`resumedEndpoint`), decoding `input()` with that endpoint's schema. While preparing, `input()` holds the zero values of the endpoint schema, or `unknownShapePlaceholder` without one, as in `graph`, which knows no endpoint. `input()` decodes the request on every call, like `output()`, so a template cannot change what later calls return. Numbers that do not fit in `int64` stay `json.Number`, so `tojson` gives the same JSON back.
- An endpoint's `response.body` is rendered by `renderEndpointResponseTemplate` with only `output`, `status`, and `run_id`; `env` and `ref` are left out so a response cannot reveal secrets or run paths.
- `run --tag NAME` selects nodes with that tag before preparation. `selected('id')` tests membership, so a shared node can conditionally call `ref()` for only the selected upstream nodes. No tag selects all nodes.
- With `async.type: cloud-tasks` (`async_cloud_tasks.go`), the webhook checks that the accepted run fits in one task with room left for the task's other fields (`checkSubmittable`, `cloudTasksMaxMessageBytes`; else `413` before the run is created) and adds a Cloud Tasks HTTP task (`cloudTasksRunMessage`: `run-format-version`, run ID, endpoint, `input-media-type`, and the request body) that Cloud Tasks POSTs to `async.url` with a Google ID token for `async.service-account` (audience `async.audience`, default `url`). Adding the task ignores the webhook request's cancellation and has its own timeout. On Cloud Run (`K_SERVICE` set) `url` may be omitted: the task goes to `https://<Host>/_katabira/tasks` (`cloudRunDeliveryPath`) made from the webhook request's `Host` (`acceptedRun.requestHost`), the audience defaults to that URL, and a delivery is verified against the URL made from its own `Host` (`deliveryTarget`, `oidcAuth.authenticateFor`). Only the service's deterministic run.app host is used: `connect` reads the project number and region from the metadata server (`resolveCloudRunHost`) and `deliveryTarget` compares `Host` with that one host, because Cloud Run routes it by `Host` while a load balancer or a custom domain may pass any `Host`, and a foreign `Host`, even a service of the same name in another project, would send the service account's ID token to that host, which could replay it here with the same `Host`; any other `Host` gets `400`. `X-Forwarded-Host` and `Forwarded`, which Cloud Run passes from the client, are never read, and outside Cloud Run `url` stays required. The same `serve` serves the delivery at the path of `url`, which must be `https` and may not be an endpoint path, and executes the run there, so no separate worker exists; the delivering instance writes the run directory itself, because it may not be the instance that accepted the run. A delivery is authenticated with `oidcAuth` (issuer `https://accounts.google.com`, claim `email`), and `decodeDelivery` checks it like a webhook request: its run ID must match `runIDPattern` since it becomes a path, its endpoint must be an async endpoint, and its input must pass `checkRunInput`. Whoever can obtain an ID token of that service account for the audience, through the queue or directly, can start any async endpoint's workflow with any run ID and input without the endpoint's own `auth`, so the service account should be dedicated to the queue. Sync runs are recorded in the same executing set as deliveries before their directory is written, so a delivery cannot run in a sync run's directory while the sync run executes, and a failed task creation marks the run `failed` only when no delivery has started it (`recordSubmitFailure`). The delivery answers `200` once the run is `success` or `failed`, so a failed workflow is not run again. Cloud Tasks retries every other status until the queue's retry limit: `409` when the run is executing in this process, `429` without a free slot, `503` while stopping or for a canceled run, and also `400`/`401` for deliveries that cannot run. A run settled here (`settledRunStatus`: it has `selection.json` and `run.json` says `success` or `failed`) is answered `200` without running; a run whose task creation was reported as failed never started, so its delivery still runs. Run records stay local, so a redelivery to another instance runs again; this happens when a delivery's response does not reach Cloud Tasks, such as after the 30-minute dispatch deadline (`cloudTasksDispatchDeadline`) or a platform request timeout, and startup warns when `run.timeout` is unset or not below the deadline. The API client is created with ADC when `serve` starts (`cloudTasksRunDelivery.connect`), not by `validate`.
- `serve` prepares and validates every endpoint DAG at startup. An `async` endpoint accepts valid requests with HTTP 202 and executes them asynchronously through an `asyncRunSubmitter`: with in-memory runs, goroutines locally and lambroutines internal extension on Lambda. Its `response.body` is rendered before the run starts, so it may not use `output` or `status` (checked at startup). A `sync` endpoint runs inside the handler with the server context and answers when the run ends: `200` with `response.body` for `success` (a run with `skipped` nodes still succeeds), `500` for `failed`, and `503` for `canceled`; failed and canceled runs get an empty body. A client disconnect does not stop a sync run. On Lambda a sync run uses the invocation itself, so the function timeout limits it. Ridge bridges Lambda HTTP events. Run status (`accepted`, then `success`, `failed`, or `canceled`) is written to `run.json`. A request body larger than 10 MiB gets `413`.
- SIGINT or SIGTERM cancels the context of `run` and `serve`. `serve` stops accepting requests (`503`) and cancels in-flight runs. A canceled run stops before its next node; a node that failed because of the cancellation is recorded as `canceled`, and `run.json` says `canceled` (`errRunCanceled`). A run whose nodes all finished before the signal keeps its own status. `--resume` runs canceled nodes again. A second signal exits at once. A panic inside a webhook run is recovered and recorded as `failed` so that it does not end the process.
- Run artifacts default to `<project>/.katabira/runs/` locally and `/tmp/.katabira/runs/` on Lambda; `KATABIRA_RUNS_DIR` overrides the root (`runArtifactsDirectory`). `clean` removes the default directory as a whole; under `KATABIRA_RUNS_DIR` or on Lambda it removes only subdirectories that hold `selection.json` or `run.json`.
- At execute time, a `ref()` or `output()` to a node with no successful result in this run is an error.
- A node's `timeout` and `run.timeout` derive contexts with `context.WithTimeoutCause` (`errNodeTimedOut`, `errRunTimedOut`). A node stopped by either is `failed`, not `canceled` (`stoppedNodeResult`), and a run past `run.timeout` returns `errRunTimedOut`, so `serve` records it as `failed`.
- `none` (a missing optional field, a JSON `null`) renders as `None` and is kept by `default` unless its second argument is true, as in Jinja2; `for`, `length`, and operators other than `~`, `==`, `!=`, `and`, `or`, and `in` fail on it. Gonja reports a bare `{{ }}` of an undefined value as `value is undefined` without its name, so tests assert katabira's own error context, not library wording.
- Enabled control structures: `if`, `for`, `raw`, `set`. `include`, `extends`, `import`, and `macro` are intentionally disabled.
- To keep literal `{{ }}` in a node body, wrap it in `{% raw %}`. The delimiters are not configurable.
- The `fromjson` filter decodes a JSON text with `decodeJSONValue`. When templates are rendered with placeholders (`nodeTemplateVars.Placeholders`: while preparing and at `serve` startup), it returns `unknownShapePlaceholder` without decoding, since the text is not known yet.
- The `shell_quote` filter quotes a value for `/bin/sh`. It passes an error value through, so an undefined value under it still fails the render.
- Undefined variables are errors (`StrictUndefined`).
- A failed `env()`, `ref()`, `output()`, or `input()` call fails the render even if a filter such as `default` swallowed it (`callErrors`).

## Tool permissions

Skill-node tools (`Read`, `Glob`, `Grep`, `Write`, `Bash`, `ReadNodeResult`, web tools) are granted through the `allowed-tools` field of the Agent Skills specification. The code is in `permissions.go`.

MCP tools are granted with `MCP(server:tool)` or `MCP(server:*)`. `.mcp.json` definitions at the project root, ancestor directories under `nodes/`, and the Skill directory merge by server name; the nearest definition replaces the whole server. Only servers with an MCP allow rule are resolved and connected when that Skill runs. stdio and Streamable HTTP are supported; MCP resources and prompts are not. String fields in server settings may use `env()`, `aws_ssm()` (Parameter Store with decryption through the AWS SDK default credentials and region), or `gcp_secret()` (Secret Manager through ADC). The MCP toolset is closed when the Skill ends. MCP servers have their own capabilities and are not confined by the file and Bash tool rules.

- Built-in denies cannot be removed (`builtinDenyTokens`): `katabira.yml`/`.yaml`, `katabira.lock`, `nodes/**`, `.mcp.json`, and `.git/**` are not editable; `profiles.yml`/`.yaml` and `.katabira/**` are not readable. Plugins add a Read deny on `plugins.install-path` and an Edit deny on every `local` plugin directory (`pluginsConfig.denyRules`), so file tools and redirections cannot replace an executable katabira starts. The directory that holds the runs is also denied wherever it is (`directoryDenyRule`); a Skill node fails when that directory contains the project (for example `KATABIRA_RUNS_DIR=.`), because the rule would deny the whole project. A profile file selected outside the project is protected by file identity.
- By default, file tools may access only the project directory and the temp directories.
- Bash commands are parsed as POSIX sh, and only simple commands joined by `&&`, `||`, `;`, and `|` are allowed.
- Bash checks redirection targets like the file tools: deny rules apply, and the target must be inside the project, the temp directories, or an allowed path.
- Bash applies Read and Edit deny rules, but not the project limit, to the file operands of `cat`, `head`, `tail`, `sed`, and `tee` (`pathCheckedCommands`), the set Claude Code checks. `tee`, `sed -i`/`-I`, and the `w`/`W` targets in sed scripts are checked as writes; sed input files, `-f` files, and `r`/`R` targets as reads. sed long options must be GNU sed options or unique prefixes of them; when a bare `-i`/`-I` or `-l` makes argument roles differ between GNU and BSD sed, every argument that is not an option name, option values included, is checked both as an input file and as a script. Operands with `[ ]` patterns, `~user`/`~+`, or brace expansion are rejected because Go's glob does not match them like the shell. Relative paths after a literal `cd` (also through `command`, `builtin`, or `exec`) are resolved from every directory the command may be in, up to 32 candidates.
- Bash rules are not a security boundary around the files a command touches. Other commands (`grep -r .`, `tar`, `git show HEAD:profiles.yml`) and scripts that open files themselves can still read denied files, and a `Bash(...)` deny on top of a bare `Bash` allow covers only the forms the parser can see. GNU sed's `e` command runs arbitrary commands, so `Bash(sed:*)` is close to allowing any command on Linux. Commands such as `cp` can also replace a shell node script, which katabira later runs with the full environment, or a plugin executable, which receives its profiles.yml entry. Checking a hash at plugin start would not close this, since the recorded hash lives in the project too. Grant narrow `Bash(...)` allow rules to Skills that read untrusted input; the allow side is what holds.
- `.git/**` blocks writes through the file tools and redirections only. A Skill allowed to run `git` can still change `.git/config` through git itself, and a project inside a repository subdirectory has its `.git` outside the project.

When changing these rules, treat them as a security boundary.

## Logging

Logs are written by `log/slog` as JSON to stderr. Failures use `Warn` or `Error`.

## Verifying changes

Run all of these before reporting work as done:

```sh
go vet ./...
gofmt -l .
go test ./...
golangci-lint run
```

- `llm_mock_test.go` is generated with gomock (`go generate`; see the directive in `agent.go`). Tests drive agents with this mock, so no API keys are needed.
- `katabira validate` (`validate.go`) runs `prepareProject` without a tag and, when there are endpoints, `prepareServer`, without running nodes.
- For an end-to-end check without an LLM, run a project that has only shell nodes: `echo hi | go run ./cmd/katabira run --project <dir>`.
- Runs that call a real LLM need provider credentials. If you cannot run one, say so in your report.

## Security review findings

- If a finding can break katabira itself regardless of how it is configured, fix it in the code.
- If the right answer depends on the user's own policy, make it a setting with a safe default.

## Working rules

- Keep changes scoped to the request. Do not commit or push unless asked.
- Stage files explicitly. Do not use `git add -A`, `git add .`, or other bulk adds.
- More than one agent may share this working tree. Before editing or committing, check `git status` and leave changes you did not make alone.
- New dependencies need a reason and should come from a well-known source.
- katabira is open source: write commit messages and pull request titles and descriptions in English.
