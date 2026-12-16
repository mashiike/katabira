# katabira の設計

## 目的と実行単位

katabira は、ファイルで定義した依存グラフに従って LLM エージェントとシェルスクリプトを実行する Go CLI である。エージェントの実行に Google ADK を使い、本体を単一の実行ファイルとして配布する。

ワークフローはノードと依存関係の定義であり、run は一つのリクエストを処理する単位である。 `run` は標準入力から一回の実行を開始し、`serve` は HTTP Webhook ごとに実行を開始する。どちらも、タグを指定するとそのタグの付いたノードだけを選ぶ。省略時は全ノードを選ぶ。タグ選択によって依存ノードが自動で追加されることはない。

## プロジェクトとノード

- `katabira.yml` は `config-version: v0` を必須とし、`name`、`profile`、`nodes`、`endpoints`、`serve`、`run`、`permissions`、`plugins` を設定できる。プロジェクト設定と既定のプロファイルファイルは `.yml` と `.yaml` の両方に対応し、両方があると警告して `.yml` を使う。
- `nodes/` の下を再帰的に探索する。ドットで始まる下位ディレクトリを除外する。 `SKILL.md` のある下位ディレクトリは一つの Skill ノードとなり、配下を別のノードとして探索しない。それ以外の `.sh` ファイルは shell ノードとなる。
- Skill ノードの ID はディレクトリ名、shell ノードの ID は拡張子を除いたファイル名である。親ディレクトリは ID に含めず、プロジェクト内での重複はエラーとする。
- Skill ディレクトリ外の `nodes/` 配下にある `.yml` と `.yaml` はスキーマファイルとなる。 `nodes:` に既存のノード ID を `name` として列挙し、`description`、`config`、`output` を任意で指定できる。同じノードを複数のスキーマファイルに定義するとエラーになる。
- `SKILL.md` のフロントマターは [Agent Skills 仕様](https://agentskills.io/specification) に従い、`name`、`description`、`license`、`compatibility`、`allowed-tools`、`metadata` を受け付ける。katabira の `provider`、`model`、`bash-envs`、`tags`、`timeout` は文字列の `metadata` に置き、リストは空白で区切る。

### ノード設定の優先順位

優先順位は上から順に次のとおり。

1. `SKILL.md` の `metadata`
2. スキーマファイルの `config`
3. `katabira.yml` の `nodes`。より深い階層を優先する
4. プロファイルの `default`

`provider`、`model`、`timeout` は最上位の設定値を使う。 `bash-envs` と `tags` は各層の値を合わせる。Skill ノードには最終的に `provider` と `model` の両方が必要になる。

`katabira.yml` の `nodes` では `+provider`、`+model`、`+bash-envs`、`+tags`、`+timeout` が設定キーとなる。他のキーは `nodes/` からのディレクトリやノードの階層に対応する。未知の `+` キーはエラーとなり、どのノードにも対応しない階層には警告を出す。

### サンプルと検証コマンド

`katabira init` はプロジェクト名と既定のプロバイダ・モデルを尋ね、プロジェクト設定、`.gitignore`、`nodes/sample/` のサンプルを作る。 `criteria` が比較条件と `report_dir` を決め、`gemini`、`claude`、`gpt` の調査を `synthesis` が統合する。 `prepare-report` が `criteria` の出力を使って保存先を準備し、`write-report` は `prepare-report` と `synthesis` を待って書き込む。比較とレポートの作成はサンプルのノードで定義する。

`graph` は依存グラフと表示ノードの説明を示し、注目ノードと深さを指定できる。 `validate` はタグで絞らないプロジェクトと定義された全エンドポイントの準備を検証する。検証ではノード本体を実行しない。 `skills install` はエージェント向けのプロジェクト編集 Skill をインストールする。利用例は [README のコマンド一覧](../README.md#commands) にある。

## グラフとテンプレート

ノード本文は Gonja のテンプレートである。準備時は `execute = false` で評価し、実際に呼ばれた `ref('id')` と `output('id')` を依存に加える。このとき作る DAG は循環を許さない。実行時は `execute = true` で、選択済みの同じノード集合と実際の値を使って再評価する。 `selected('id')` を使うと、共有ノードは今回選択された上流だけに依存できる。

### 結果参照と値の参照

| 呼び出し | 実行時に返すもの |
| --- | --- |
| `ref('id')` | shell ノードには上流の `result.json` のパス。Skill ノードには `ReadNodeResult` に渡す `<run-id>/<id>`。 |
| `output('id')` | 上流結果の `output` に保存した JSON 値。スキーマがある場合は全フィールドを持つオブジェクトで、省略された任意フィールドは `none` になる。 |
| `input()` | 実行の入力。CLI の入力モードやエンドポイントの入力スキーマとメディアタイプに従ってデコードする。 |

実行時の `ref()` と `output()` には、同じ run 内で成功した上流結果が必要となる。値による分岐で実行時に初めて到達する呼び出しは、準備時に依存として捕捉できない。タグ付き `run` と `serve` は未宣言の呼び出しを拒否する。タグなしの `run` は、そのノードが同じ run ですでに成功していれば参照できる。

準備時の `input()` と `output()` はスキーマがあれば各フィールドのゼロ値を返す。配列には要素が一つあり、存在しないフィールドや `[0]` 以外の要素を参照すると準備時に失敗する。スキーマがなければ任意のフィールドに応答する代替値を返す。 `graph` の入力にもエンドポイントのスキーマは適用しない。 `input()` や `output()` のフィールド参照は可能だが、形に依存しないよう `tojson` で値全体を渡すことを推奨する。JSON の整数は `int64` に収まる場合はその整数型で扱い、スキーマなしの値でそれ以外の数値は `json.Number` として精度を保つ。デコードは呼び出しごとに行う。

### 評価環境

- ノード本文では `env`、`ref`、`output`、`input`、`selected`、`execute`、`run_id` が使える。shell ノードは実行時に `gcp_secret()` で Secret Manager のバージョンを ADC で取得できる。値を含む `rendered.sh` は run ディレクトリにモード `0600` で保存する。
- 制御構文は `if`、`for`、`raw`、`set` を許可する。 `include`、`extends`、`import`、`macro` は無効とする。区切り文字は固定で、リテラルの `{{ }}` は `{% raw %}` で囲む。
- `fromjson` は JSON テキストをデコードする。準備時は入力の値を確定できないのでスキーマなしの代替値を返す。 `shell_quote` は `/bin/sh` 向けに値を引用し、エラー値をそのまま伝える。
- 欠けた任意フィールドや JSON の `null` は `none` となり、本文では `None` とレンダリングされる。 `default` フィルターで `none` を置き換えるには第2引数に `true` を渡す。 `is none` で判定できる。 `for`、`length`、大小比較などは `none` に対してエラーになる。
- 未定義変数とテンプレート評価中の panic はレンダリングエラーになる。 `env()`、`ref()`、`output()`、`input()` のエラーは、フィルターが戻り値を置き換えてもレンダリングを失敗させる。

## 実行入力

`run` の `--input text|json` は標準入力の扱いを選ぶ。既定は `text` とする。 `json` は `application/json` として読み、無効な JSON は実行を作る前に拒否する。

`serve` では `Content-Type` のメディアタイプを使う。JSON として扱うのは `application/json` と `application/*+json` である。スキーマのない GET で本文が空の場合は、クエリ文字列を展開せずテキストとして渡す。

| 入力スキーマ | JSON メディアタイプ | それ以外または指定なし |
| --- | --- | --- |
| あり | 検証済みオブジェクト。無効な JSON やスキーマ違反は `422`。 | `415`。 |
| なし | JSON の値。無効な JSON は `400`。 | テキスト。 |

エンドポイントの `input` スキーマは外部入力を検証する。ノードが生成するデータの契約は各ノードの出力スキーマで定義する。Skill ノードには入力のテキストを最初のメッセージとして渡し、型付きの入力はテンプレートの `input()` で得られる。

## ノード実行と出力

エンジンは依存順に一つずつノードを実行する。上流の失敗や `skip_downstream` は下流を `skipped` にする。 `skip_downstream` 自体は実行全体の失敗として扱わない。

Skill ノードはレンダリングした `SKILL.md` 本文をエージェントの指示に使う。shell ノードはレンダリングしたスクリプトをプロジェクトディレクトリで `/bin/sh` に渡し、`KATABIRA_RESULT_FILE` が示すファイルから結果を受け取る。両者の制御 JSON は `status`、`output`、`remarks` を持つ。ノードが報告できる状態は `success`、`failed`、`skip_downstream` で、`skipped` と `canceled` はエンジンが記録する。

### 出力スキーマ

出力スキーマはフラットな JSON オブジェクトを定義し、フィールドにスカラー（`string`、`number`、`integer`、`boolean`）またはその配列を使える。両種のノードはスキーマファイルの `output:` で宣言できる。Skill ノードは同じフィールド一覧を JSON で、本文中の一つの `json output-schema` コードフェンスにも宣言できる。両方に宣言するとエラーになる。フェンスは指示から除き、宣言から作った JSON Schema を指示に加える。shell ノードの結果はスクリプト終了後に検証する。

### `raw` と `output`

`result.json` の共通フィールドは `run-format-version`、`status`、`raw` と、値がある場合の `output`、`remarks` である。 `raw` はノードの出力をテキストとして保持する JSON 文字列である。ノードの制御 JSON にある出力が文字列ならその中身を保存し、その他の JSON 値なら JSON のテキストを保存する。

成功には `null` 以外の出力値が必要となる。出力スキーマがあれば `raw` を JSON として解析して検証したオブジェクトを `output` に保存する。スキーマがなければノードが書いた JSON 値をその型のまま保存する。出力の解析や検証に失敗したときは取得済みの `raw` を残し、ノードを失敗として記録して `output` を省く。型を保持する理由は [ADR 0001](adr/0001-preserve-json-output.md) に記載する。

## 実行記録と再開

実行記録の既定ディレクトリはローカルでは `<project>/.katabira/runs/<run-id>/`、Lambda では `/tmp/.katabira/runs/<run-id>/` である。ローカルのサンプルは `.katabira/` を Git の対象から除外する。 `katabira.yml` の `run.store` にローカルパスを指定すると、そこを実行記録の親ディレクトリとする。相対パスはプロジェクトからの位置とし、`KATABIRA_RUNS_DIR` より優先する。 `run.store` がローカルパスでなければ `KATABIRA_RUNS_DIR` で親ディレクトリを変更できる。

`katabira.yml` の `run.store` に `s3://<bucket>/<prefix>` または `gs://<bucket>/<prefix>` を指定すると、実行記録の写しをオブジェクトストレージに保存する。値は `env()` で描画でき、空ならローカルだけに保存する。 `://` を含む値は URI とみなし、その他のスキームは設定の読み込み時にエラーとする。 `s3://` は AWS SDK の既定の認証と、URI のクエリ `region`、`endpoint`、`use_path_style` を使う。 `gs://` は ADC を使い、`STORAGE_EMULATOR_HOST` があればそのエミュレーターに認証なしで接続する。クエリは受け付けない。

- ノードはこれまでどおりローカルの実行ディレクトリで実行する。オブジェクトのキーは `<prefix>/<run-id>/<run ディレクトリ内の相対パス>` とし、URI のパスをそのまま使う。
- 記録はローカルに書いた直後に保存先へ写す。受理時の `input.txt` と `run.json`、開始時の `selection.json`、状態変化ごとの `state.json`、ノード完了時のそのノードのファイル（`result.json` を最後）、終了時の `run.json` の順で写す。写せない場合は run を失敗させる。終了時の `run.json` の失敗はログに記録する。
- `run --resume` は保存先にある run をローカルの実行ディレクトリへ上書きで取り戻してから再開する。保存先にない場合はローカルの記録を使う。
- `clean` はローカルの写しだけを削除する。保存先の削除はバケットのライフサイクル設定に任せる。

| ファイル | 内容 |
| --- | --- |
| `input.txt` | run 全体の入力。 |
| `selection.json` | タグ、ノード順、入力メディアタイプ（`input-media-type`）、Webhook の場合は `endpoint`。 |
| `state.json` | ノードごとの状態。 |
| `run.json` | Webhook での実行状態。 `accepted` から `success`、`failed`、`canceled` のいずれかに遷移する。 |
| `nodes/<id>/result.json` | ノード結果。 |
| `nodes/<id>/final.txt` | Skill ノードが返した最終応答。 |

JSON の主要な実行記録（`selection.json`、`state.json`、`result.json`、`run.json`）に `run-format-version: v0` を記録する。この版は run ディレクトリ全体の形式を表す。

`run --resume` は保存済みの入力とメディアタイプで再開し、成功済みの結果を検証して再利用する。結果未保存のノードと成功以外のノードは再実行の対象となる。 `selection.json` がない場合、または選択記録や選択されたノードの保存済み結果に版がないか異なる場合は拒否する。タグ、エンドポイント、ノード順が保存時と異なる場合も拒否する。Webhook から開始した実行の再開には同じパスのエンドポイントが必要で、その入力スキーマを使う。 `--resume` と `--input` は併用できない。

`clean` は既定のローカルディレクトリをまとめて削除する。 `KATABIRA_RUNS_DIR` の指定時と Lambda では、直下にあり `selection.json` または `run.json` を持つ実行ディレクトリだけを削除する。

## タイムアウトとキャンセル

ノードの `timeout` と `run.timeout` は任意で、既定では制限しない。ノードが時間切れになると `failed` となる。実行全体が時間切れになると実行中のノードを停止し、新しいノードを開始せず、実行を `failed` とする。

SIGINT または SIGTERM で実行をキャンセルし、`serve` は新しいリクエストを `503` で拒否する。キャンセル後に次のノードは開始せず、キャンセルにより停止したノードと実行を `canceled` とする。シグナル前に全ノードが完了した実行は元の結果を保持する。二度目のシグナルで即時終了する。Webhook の run 中の panic はその実行の失敗として扱い、サーバーは処理を続ける。SIGKILL や Lambda のタイムアウトでプロセスが強制終了すると、最終状態を書けず `run.json` が `accepted` のまま残ることがある。

## プロファイルとプロバイダ

プロファイルは `profiles.yml` の `profiles.<name>.default` に既定の provider と model、`providers` に各プロバイダの設定と認証を持つ。CLI の `--profiles` でファイルを、`--profile` やプロジェクトの `profile` で名前を指定できる。ファイル内の名前は CLI、プロジェクト設定、既定の `main` の順で選ぶ。一つの run で使うプロファイルは一つとする。プロファイルの `async` は非同期 Webhook の実行方式を選ぶ。プロバイダには自身の設定だけを渡し、値のテンプレートは `env()` だけを使える。組み込みプロバイダの設定では未知のキーをエラーにする。

プロファイルファイルがなく CLI とプロジェクトで指定もない場合、`init` と同じ既定設定を持つ組み込みプロファイルを使う。選択された Skill ノードが使うプロバイダを準備時に構築する。構築できない場合は実行やサーバーの起動を拒否する。同一の実行で各ノードがプロバイダを共有し、`serve` ではエンドポイント単位でリクエスト間でも共有する。終了時と準備失敗時には取得済みのリソースを閉じる。

組み込みプロバイダは `gemini`（`google`）、`anthropic`（`claude`）、`openai`、`ollama`、`bedrock`。Gemini API は API キー、Vertex AI は ADC を使う。Claude は API キーまたは WIF（AWS STS、GitHub Actions、gcloud）、Bedrock は AWS の標準認証を使える。対応する認証と設定例は [README のプロファイル節](../README.md#profilesyml) にある。

`WebSearch` と `WebFetch` はプロバイダ共通のツール名である。プロバイダが検索を提供しない場合は `WebSearch` を未対応とし、取得を提供しない場合には katabira の取得処理を使う。

## プロバイダプラグイン

プラグインの拡張点はプロバイダである。 `plugins.packages` の各項目は組み込み名・別名と重複しない `name` と、`source`（`github.com/<owner>/<repo>`）および固定の `version`、または開発用の `local` を持つ。 `install-path`（既定 `.katabira/plugins`）と `local` はプロジェクト配下のディレクトリに限る。 `serve` はローカルプラグインを拒否する。

- `deps` は github.com の GitHub Releases から Linux、macOS、FreeBSD 向けのプラットフォーム別の `_<GOOS>_<GOARCH>.tar.gz` を解決する。一つのプラットフォームに複数の候補があればエラーになる。チェックサムファイルは `checksums.txt` または `*_checksums.txt` のいずれか一つを要求する。認証トークンはリダイレクト時も API ホストにだけ渡す。
- `katabira.lock` は `lock-version: v0`、各宣言の `name`、`source`、`version`、`local` に基づく `declaration-hash`、各リリースのチェックサムファイル名とプラットフォーム別アセットの SHA-256 を記録する。ローカルプラグインでは `local` を記録する。
- アーカイブのルート直下の通常ファイル `katabira-plugin-<name>` だけを取り出す。検証済みの配置を一時ディレクトリからリネームし、取得元と SHA-256 を示す `.verified` を実行ファイルの隣に置く。 `deps` はマーカーがロックと一致しなければ再インストールする。 `run` と `serve` は宣言ハッシュ、ロックされたバージョン、マーカー、実行ファイルの種類を確認してから起動する。
- ホストは go-plugin と gRPC で子プロセスに接続する。モデルのリクエストとレスポンスは ADK の型を JSON として送る。設定は JSON で一度だけ `Configure` に渡す。ホストから継承する環境変数は `PATH`、`HOME`、`USER`、`LANG`、`LC_*`、`TMPDIR` に限る。
- 公開の Go インターフェースとハンドシェイクは [pkg/katabiraplugin](../pkg/katabiraplugin/) に置く。 `ServeProvider` は呼び出し単位で panic を処理し、親プロセスが変わったら終了する。ワイヤ形式は [katabira_plugin_v1.proto](../pkg/katabiraplugin/pluginpb/katabira_plugin_v1.proto) で定義する。

## ツール権限

Skill の `allowed-tools` は `Read`、`Glob`、`Grep`、`Write`（`Edit` で許可）、`Bash`、`WebSearch`、`WebFetch` と MCP ツールの許可に使う。 `ReadNodeResult` は依存を持つ Skill に提供し、同一 run の宣言済みの上流だけを参照できる。

### ファイルアクセスと Bash

- ファイルツールの既定範囲はプロジェクト内と一時ディレクトリとする。組み込みの拒否規則を優先し、プロジェクト単位で `permissions.deny` を追加できる。
- `katabira.yml`、`katabira.yaml`、`katabira.lock`、`nodes/**`、`.mcp.json`、`.git/**`、ローカルプラグインのディレクトリの編集を拒否する。 `profiles.yml`、`profiles.yaml`、選択されたプロファイルファイルは読み取りと編集の両方を拒否する。 `.katabira/**`、実行記録の親ディレクトリ、プラグインの `install-path` の読み取りを拒否する。選択されたプロファイルはプロジェクト外にあってもファイルの同一性で保護する。実行記録の親ディレクトリがプロジェクトを内包する場合は Skill ノードを失敗させる。
- Bash は POSIX sh として解析し、単純コマンドと `&&`、`||`、`;`、`|` での連結を許可する。ツールの環境変数は `PATH`、`HOME`、`USER`、`LANG`、`LC_*`、`TMPDIR` と `bash-envs` で追加した名前に限る。
- リダイレクトにはファイルツールと同じ範囲と拒否規則を適用する。 `cat`、`head`、`tail`、`sed`、`tee` のファイル引数には Read と Edit の拒否規則を適用し、プロジェクト範囲の制限は適用しない。 `tee`、`sed -i` と `-I`、sed スクリプトの `w` と `W` の対象は書き込み扱いとし、sed の入力ファイル、`-f`、`r`、`R` の対象は読み取り扱いとする。
- sed の長いオプションは GNU sed のオプションまたは一意に特定できる接頭辞に限る。単独の `-i`、`-I`、`-l` で GNU と BSD の引数解釈が異なる場合、オプション名以外の引数をファイルとスクリプトの両方として検査する。シェルとパターン解釈が異なる `[ ]`、ユーザー指定のチルダ展開、波括弧展開などの引数は拒否する。リテラルの `cd` 後に現れる相対パスは、`command`、`builtin`、`exec` 経由の場合も、取りうる最大 32 個の作業ディレクトリから解決する。
- ファイルやリダイレクトの検査は Bash コマンド自体のファイルアクセスを隔離しない。コマンドが直接開くファイルやプロジェクト外の `.git` に保護を広げる仕組みではない。GNU sed のコマンド実行機能も Bash の権限で動く。信頼できない入力を読む Skill の Bash 許可は操作単位で絞る。Skill による保護対象ファイルの変更を検出した場合は、そのノードを失敗として実行を停止する。

### MCP

`.mcp.json` はプロジェクトルート、`nodes/` 配下の祖先ディレクトリ、Skill ディレクトリに置ける。異なるサーバー名の定義は継承し、同名なら Skill に最も近い定義がそのサーバーの設定全体を置き換える。

`MCP(server:tool)` または `MCP(server:*)` で許可されたサーバーだけを Skill の実行時に解決・接続し、ノードの終了時に閉じる。stdio と Streamable HTTP の tools に対応する。MCP サーバーはファイルアクセスや Bash の許可と独立した権限で動作する。接続方式と設定例は [README の MCP 節](../README.md#mcp-servers) にある。

サーバー設定の文字列を `env()`、`aws_ssm()`、`gcp_secret()` で展開できる。SSM Parameter Store は AWS SDK 既定の認証とリージョンを使い、復号を有効にする。Secret Manager は ADC を使う。

## Webhook エンドポイント

`serve` は `katabira.yml` の全 `endpoints` を起動前に準備し、各エンドポイントの DAG を検証する。各設定に `path` と `auth` を必須とし、`methods`、`tag`、`input`、`invocation`、`response` は省略できる。既定メソッドは POST。GET、POST、PUT、PATCH、DELETE を設定でき、OPTIONS には共通で応答する。

ローカル HTTP サーバーではヘッダーを最大 10 秒で読み、`serve.read-timeout`（既定 30 秒）を本文を含むリクエスト全体に適用する。本文が 10 MiB を超えた場合は `413` を返す。 `serve.max-concurrent-runs`（既定 10）はプロセス内の実行数を制限する。同期実行とインメモリの非同期実行では、認証と入力の読み取り・検証が済んでから枠を取る。上限に達していれば実行を作らず `429` を返す。Cloud Tasks を使う非同期実行では、タスクの配信時に枠を取る。

### 認証

各エンドポイントは `auth.type` を必須とし、`bearer`、`basic`、`oidc`、`none` を選べる。認証なしで公開する場合も `type: none` を明示する。 `type` は設定されたリテラルを使う。その他の値の `env()` は起動時に展開し、未知のキーはエラーになる。認証方式の明示を求める理由は [ADR 0002](adr/0002-explicit-webhook-auth.md) に記載する。

パスとメソッドの確認後、本文を読む前に認証する。OPTIONS は認証不要である。共有シークレットは長さを含め定数時間で比較する。認証に失敗したら `WWW-Authenticate` を含む `401` を返し、警告を記録する。

OIDC は発行元、対象 audience、指定したクレームを検証する。 `iss`、`aud`、`exp`、`iat`、`nbf` 以外の呼び出し元を制限するクレームを一つ以上要求し、クレーム値を文字列で比較する。発行元の discovery は初回リクエスト時に行い、HTTP 通信のタイムアウトを 10 秒とする。discovery 中および discovery 失敗から 30 秒の間は `Retry-After` 付きの `503` を返す。discovery 後の鍵取得失敗は検証の失敗として `401` を返す。

### 呼び出し方式とレスポンス

`invocation` の既定値は `async`。非同期実行を受理すると `202` を返し、バックグラウンドで処理する。既定の `in-memory` 方式ではローカルは goroutine、Lambda は lambroutines の内部拡張を使う。プロファイルで `cloud-tasks` を選ぶと配信先で実行する。投入に失敗した場合は `500` を返す。

`sync` は結果を待って応答する。クライアントが切断してもサーバーのコンテキストで実行を続け、終了まで実行枠を保持する。

| 実行状態 | HTTP | 応答本文 |
| --- | --- | --- |
| `success` | `200` | `response.body` または空。 |
| `failed` | `500` | 空。 |
| `canceled` | `503` | 空。 |

`response` を指定する場合は `content-type` と `body` の両方を必須とし、省略時は本文を空とする。本文テンプレートに渡すのは `output('id')`、`status('id')`、`run_id` に限る。非同期の本文は実行前にレンダリングするため `output()` と `status()` を使えない。使えない参照は起動時に検証する。成功後に本文のレンダリングに失敗した場合、HTTP 応答は `500` となり、実行記録は `success` のままとする。

### Cloud Tasks での非同期実行

プロファイルの `async.type` はリテラルで `in-memory`（既定）、`cloud-tasks`、`sqs` のいずれかを指定する。Cloud Tasks を使う場合は `queue`、`service-account`、配信先の HTTPS の `url` を設定する。 `audience` の既定値は配信先 URL とする。そのパスは同じ `serve` が配信用に受け付け、Webhook エンドポイントのパスとは重複できない。Cloud Tasks のクライアントは `serve` 起動時に ADC で作る。 `validate` は設定の検証を行う。設定例と必要な権限は [README の Cloud Tasks 節](../README.md#async-runs-through-cloud-tasks) にある。

- Cloud Run では `url` を省略できる。その場合は `K_SERVICE` とメタデータサーバーのプロジェクト番号・リージョンから決まる `run.app` のホストだけを受理し、配信パスを `/_katabira/tasks` に固定する。受付と配信の両方で `Host` を検証し、別のホストには `400` を返す。 `X-Forwarded-Host` と `Forwarded` は配信先の決定に使わない。
- タスクには実行形式の版、run ID、エンドポイント、入力メディアタイプ、本文を含める。シリアライズ後のタスク本文が 1 MiB から 16 KiB を引いた上限を超えれば、run を作らず `413` を返す。タスクの作成はクライアントの切断から独立した 30 秒の制限で行う。作成が失敗と報告された場合、同じインスタンスで実行が始まっていないときに `failed` を記録する。
- 配信では Google 発行の ID トークンの audience と、`service-account` に一致する `email` を検証する。配信の認証は各 Webhook の認証から独立しているので、配信用アカウントのトークンを取得できる主体は全非同期エンドポイントの run を開始できる。配信した run ID の形式、エンドポイントが非同期であること、入力がエンドポイントの契約に合うことも検証する。
- 配信を受けたインスタンスが実行記録を作る。同じインスタンスですでに実行中の run と同じ ID は `409`、実行枠がなければ `429`、停止中やキャンセル時には `503` を返す。実行を終えて `success` または `failed` を記録した場合、同じインスタンスへの再配信を含めて `200` で応答する。 `run.store` がオブジェクトストレージなら完了の判定に保存先の記録を使い、別インスタンスへの再配信にも `200` で応答する。 `200` を受け取れない配信はキューの上限まで再試行される。
- 完了状態を保存できなければ `500` を返す。共有先への保存だけが失敗した場合、ローカルの完了記録が残るインスタンスへの再配信では DAG を再実行せず、`run.json` の共有保存だけを再試行する。共有先にもローカルにも完了記録がない場合（別インスタンスへの再配信など）は、完了済みと判定できず再実行されうる。
- 配信期限は 30 分。プラットフォームのリクエスト制限で早く切断される場合もある。 `run.store` がオブジェクトストレージでなければ実行記録はインスタンスごとに保持するため、別インスタンスへの再配信で同じ run が再実行されうる。オブジェクトストレージでも、別インスタンスで実行中の run や途中で止まった run は最初から再実行されうる。

### Amazon SQS での非同期実行

`async.type: sqs` では `queue-url` に SQS キューの URL を設定する。受理した run はキューへ送り、同じ `katabira serve` が受け取って実行する。別のワーカーは要らない。クライアントは `serve` 起動時に AWS SDK の標準設定で作り、`GetQueueAttributes` でキューの `MaximumMessageSize` と `VisibilityTimeout` を読む。 `AWS_ENDPOINT_URL` と `AWS_ENDPOINT_URL_SQS` はローカルのエミュレーターに向けるために使える。設定例と必要な権限は [README の SQS 節](../README.md#async-runs-through-amazon-sqs) にある。

- メッセージは Cloud Tasks のタスク本文と同じ形で、実行形式の版、run ID、エンドポイント、入力メディアタイプ、本文を含む。 `MaximumMessageSize` を超えるなら run を作らず `413` を返す。送信はクライアントの切断から独立した 30 秒の制限で行い、失敗が報告された場合の扱いは Cloud Tasks と同じとする。
- 受け取り方は実行基盤で変わる。Lambda のハンドラーとして動く場合（Ridge の `AsLambdaHandler`）は、SQS のイベントソースマッピングが渡すバッチを処理し、それ以外のイベントは Ridge と同じく HTTP として扱う。それ以外ではプロセス内のワーカーがロングポーリングで受け取る。
- 受け取ったメッセージの判定は Cloud Tasks の配信と共通とする。実行を終えて `success` または `failed` を記録した run（決着済みの run の再配信を含む。`run.store` があれば別インスタンスの記録も使う）だけを確認済みとし、メッセージを削除する。実行中の重複、実行枠の不足、停止中、キャンセル、完了状態の保存失敗、検証できないメッセージは削除せず、再配信に任せる。検証できないメッセージはキューの redrive policy でデッドレターキューへ移すことを想定する。
- Lambda では `ReportBatchItemFailures` を有効にしたイベントソースマッピングを前提とし、削除しないメッセージを `batchItemFailures` で返す。可視性タイムアウトは関数のタイムアウトより長くする。ローカルのワーカーは、実行中のメッセージの可視性タイムアウトをその半分ごとに延長し、開始できなかったメッセージは 10 秒後に再び見えるようにする。
- 送信元の Webhook 認証とは別に、キューへ送信できる主体は全非同期エンドポイントの run を開始できる。

### Lambda

Ridge が HTTP イベントを渡し、同期 run は Lambda 呼び出し自体の制限時間に従う。実行環境は進行中の run が終わった後に次の呼び出しを取る。 `max-concurrent-runs` は Lambda 全体の同時実行数に適用されない。既定の `/tmp` の実行記録は実行環境とともに失われるため、残す場合は `run.store` に S3 の URI を指定する。相対パスの `run.store` はプロジェクトの配置先を指し、Lambda では書き込めない。成果物をファイルに書くノードには書き込み可能な保存先が必要となる。
