# ロードマップ

公開版の変更は [CHANGELOG](../CHANGELOG.md) に記録する。候補のリリース時期と順序は未定。

| 項目 | 進み具合 | 仕様・論点 |
| --- | --- | --- |
| タグ付きワークフロー、実行記録、再開 | 利用可 | [実行単位](design.md#目的と実行単位)、[実行記録と再開](design.md#実行記録と再開) |
| HTTP Webhook、Lambda、Cloud Tasks、SQS | 利用可 | [Webhook](design.md#webhook-エンドポイント)、[Cloud Tasks](design.md#cloud-tasks-での非同期実行)、[SQS](design.md#amazon-sqs-での非同期実行) |
| プロバイダプラグインと MCP tools | 利用可 | [プラグイン](design.md#プロバイダプラグイン)、[MCP](design.md#mcp) |
| HTTP による実行管理 | 候補 | [状態取得、再試行、中断](open-questions.md#実行状態の-http-api-と再試行中断) |
| オブジェクトストレージへの実行記録の保存（`run.store`） | 開発中 | [実行記録と再開](design.md#実行記録と再開)、[重複実行と再開](open-questions.md#再配信された-run-の重複実行と途中からの再開) |
| ほかの実行基盤でのキュー | 候補 | [キュー](open-questions.md#実行基盤ごとのキュー) |
| ノードの実行条件とコードノードの拡張 | 検討中 | [実行条件](open-questions.md#ノードの実行条件)、[コードノード](open-questions.md#shell-以外のコードノード) |
| A2A と共有 Artifact | 将来候補。初期スコープ外 | [Task 対応](open-questions.md#a2a-task-と-run-の対応)、[Part 対応](open-questions.md#a2a-part-と入出力の対応)、[共有 Artifact](open-questions.md#共有-artifact) |
| MCP resources と prompts | 将来候補 | [MCP の論点](open-questions.md#mcp-resources-と-prompts) |
