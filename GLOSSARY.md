# katabira glossary / 用語集

## Workflow / ワークフロー

A project's nodes and their dependency relationships. A tag can select a subset for a particular run.

_Avoid_ — job, when referring to the workflow definition.

## Run / 実行

One processing of a request by a selected workflow, identified by a run ID. Resuming continues the same run.

_Avoid_ — invocation, when referring to the run rather than an endpoint's invocation mode or a Lambda invocation.

## Node ID / ノード ID

The project-wide name used to address a node in templates. Parent directory names are excluded.

_Avoid_ — node path.

## Skill node / Skill ノード

A workflow node defined by a `SKILL.md` that katabira runs as an LLM agent.

_Avoid_ — project editing skill, which is the separate coding agent skill installed by `katabira skills install`.

## Shell node / shell ノード

A workflow node defined by a `.sh` file outside a Skill directory and executed with `/bin/sh`.

_Avoid_ — Bash tool, which is a tool a Skill node may use.

## Tag / タグ

A label that selects nodes for a run or endpoint. Tag selection does not add dependencies automatically.

_Avoid_ — dependency, workflow ID.

## Result reference / 結果参照

The dependency and handle created by `ref('id')`. A shell node receives a file path, and a Skill node receives an ID for `ReadNodeResult`.

_Avoid_ — output value.

## Run input / 実行入力

The request supplied to one run by standard input or an endpoint. Templates access its decoded value with `input()`.

_Avoid_ — node output.

## Node result / ノード結果

The saved record of one node's outcome. It has a status and can store its original output text, JSON output value, and remarks.

_Avoid_ — output, when referring to the whole record.

## Raw output / 元の出力テキスト

The node's original output text saved as the `raw` string in its result.

_Avoid_ — raw JSON, because the text need not be valid JSON.

## Output value / 出力値

The JSON value stored in a successful node result's `output` and returned by `output('id')`. With an output schema it is a validated object.

_Avoid_ — result path, raw output.

## Run records / 実行記録

The run input, metadata, results, and related files saved together in the run directory.

_Avoid_ — shared Artifact, which refers to a possible workflow feature.

## Profile / プロファイル

A named set of default model settings and per-provider configuration. A run selects one profile, and individual Skill nodes can select different providers within it.

_Avoid_ — provider.

## Provider / プロバイダ

An integration that supplies an LLM model to Skill nodes and may supply web tools. It may be built in or supplied by a plugin.

_Avoid_ — model, which is selected within a provider.
