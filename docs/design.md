# Katabira の確定済み設計

この文書は、これまでの議論で採用した設計を記録する。実装済みという意味ではない。現行コードとの差と、まだ決めていない点は [discussion.md](discussion.md) に記す。

## 目的と実行単位

Katabira は、プロジェクト内のファイルから依存グラフを準備し、Agent Skills と shell script をノードとして実行する Agentic Workflow エンジンである。`run` は一回の実行リクエストを処理する。タグを指定しなければ全ノードを実行対象とする。タグを指定すると、そのタグを持つノードを選んで今回の DAG を構築する。`serve` は複数の Webhook エンドポイントから実行を開始する。A2A エンドポイントは対象に含めない。

本体は Go で書き、Agent の実行には Google ADK を使う。単一実行ファイルでの配布を重視する。非 Agent ノードは `.sh` を一種類目のコードノードとする。

## プロジェクトとノード

```text
project/
├── katabira.yml
├── profiles.yml
├── .gitignore
└── nodes/
    └── sample/
        ├── criteria/SKILL.md
        ├── gemini/SKILL.md
        ├── prepare-report.sh
        └── schema.yml
```

- `nodes/` 以下を再帰的に探索する。`SKILL.md` を置いたディレクトリが Skill ノードであり、その下は Skill の構成要素として扱う。下位の `.sh` は別ノードにしない。`SKILL.md` の入れ子も扱わない。
- `.sh` ファイルは shell ノードである。たとえば `nodes/sample/reports/prepare-report.sh` のノード ID は `prepare-report` であり、親ディレクトリ名は ID に含めない。一方、`nodes/sample/criteria/SKILL.md` がある場合、その下の `prepare-report.sh` は別ノードにしない。
- `katabira init` は質問を通じてサンプルプロジェクトと `.gitignore` を作る。サンプルノードは `nodes/sample/` に置く。
- ローカルでは `.katabira/` を実行時に作り、`.gitignore` で除外する。実行記録は `.katabira/runs/<run-id>/` 以下に置く。Lambda では読み取り専用のコード領域を避け、既定では `/tmp/.katabira/runs/<run-id>/` を使う。`KATABIRA_RUNS_DIR` で変更できる。

## グラフとテンプレート

ノード内の `{{ ref('node-id') }}` は上流ノードへの依存を表す。テンプレートは準備時と実行時に評価する。準備時の `ref` は依存を収集し、実行時の `ref` はその実行に属する上流結果を指す。タグで選んだノード集合は両フェーズで固定する。`selected('node-id')` を使うと、共有ノードは今回選ばれた上流ノードだけを `ref` できる。タグ付き実行と `serve` では、実行時に準備時にない `ref` が現れたらエラーにする。`{{ output('node-id') }}` も依存を表すが、置き場所ではなく上流結果の `output` の値を返す。出力スキーマがあればスキーマの全項目を持つオブジェクト、なければノードが書いた JSON の値（オブジェクトや文字列）そのものである。準備時はスキーマのゼロ値を返すので、スキーマがあれば項目名の誤りは準備時に検出でき、スキーマのない値は準備時にどの項目にも答えるので、その項目名の誤りはノードの実行時に分かる。一方、出力値による分岐の中でだけ呼ぶ `ref`・`output` は依存として収集できない。

`{{ input() }}` は実行への入力を返す。エンドポイントに `input` スキーマがあれば検証済みのオブジェクト、なければ `Content-Type` が `application/json`（または `+json` の型）の本文は JSON の値、それ以外はテキストである。`input` スキーマのあるエンドポイントは JSON 以外の `Content-Type` を 415 で拒否し、スキーマのないエンドポイントは JSON と名乗って JSON でない本文を 400 で拒否する。`run` は `--input json` を指定したときだけ標準入力を JSON として扱い、JSON でなければ実行を始めない。`input()`・`output()` の項目の参照（`input().channel` など）は使えるが、上流や入力の形が変わると壊れやすいので公式には非推奨とし、`tojson` で丸ごと渡す使い方を勧める。

テンプレート関数は `env`、`ref`、`output`、`input`、`selected` を使う。プロファイルでは `env` のみ、Skill と shell ノードでは５つとも使える。エンドポイントのレスポンス本文では `output`、`status` と `run_id` だけを使い、秘匿値や run の置き場所を応答に出さないよう `env` と `ref` は渡さない。ノードの実行可否を決める条件はノード定義側に持ち、エンジンが評価する方向とする。条件式の設定構文と実行規則はまだ確定していない。

## プロファイルと Agent 設定

プロジェクトの `profiles.yml` を既定とし、CLI 引数で別のファイルを選べる。プロジェクト設定が使用するプロファイルを指定する。プロファイルは複数プロバイダの認証設定を持てる。既定の provider / model はセットで選び、各 Skill の YAML frontmatter などで provider と model を上書きできる。ノードごとのプロファイル切り替えは想定しない。認証情報の参照には `{{ env('NAME') }}` を使える。

現在の対象プロバイダは Gemini、Claude、OpenAI、Ollama、Bedrock である。Claude には API key と WIF を用意し、WIF の認証元には AWS STS、GitHub Actions、gcloud を含める。Bedrock は AWS 認証を使う。

## Skill のツールと MCP

Skill の `allowed-tools` が使用可能なツールを指定する。`WebSearch` と `WebFetch` は共通のツール名で公開し、実際の処理は選択したプロバイダに委ねる。Ollama の WebSearch は未対応エラーとし、WebFetch は Katabira 側で処理する。

MCP サーバー設定には `.mcp.json` を使い、プロジェクトルート、`nodes/` 以下の祖先ディレクトリ、Skill ディレクトリに置ける。同名サーバーは Skill に近い定義が全体を置き換え、別名の定義は継承する。Skill の `allowed-tools` が `MCP(server:tool)` または `MCP(server:*)` で許可したサーバーだけを実行時に接続する。stdio と Streamable HTTP に対応し、tools を使う。resources と prompts は未対応である。設定の文字列値には `env()` と `aws_ssm()` を使え、SSM は AWS SDK の標準認証設定を使う。

## 実行結果

各ノードは実行制御に必要な結果をエンジンへ返す。成功・失敗・下流スキップなどの状態と、必要な remarks を扱う。ノード結果と実行記録は run ディレクトリに保存し、後続ノードは `ref` や専用ツールから参照できる。

`result.json` はノード間で共通の形とする。`raw` はノードの元の出力テキストを保存する string である。成功時の `output` は、ノード定義に `output` がある場合は raw を JSON として解析・検証した object、定義がない場合はノードが書いた JSON の値をそのまま保存する。解析・検証に失敗した場合も raw を残し、ノードを失敗として扱い、`output` は保存しない。失敗やスキップでは `output` がない場合がある。

run ディレクトリに保存する JSON（`selection.json`、`state.json`、`result.json`、`serve` の `run.json`）には、保存形式の版を `run-format-version` として記録する。現行は `v0` である。katabira が v0 の間は、ユーザーが明示したときだけ版を上げる。v1 以降は、run が書くファイルやその形を変えるたびに版を上げる。`selection.json` には実行への入力の media type（`input-media-type`）と、`serve` から始まった run ならその endpoint のパス（`endpoint`）も記録し、`--resume` は同じ扱いで `input()` を返す。`--resume` は版が記録されていない、または異なる run を再開しない。

Skill の出力定義は、スキーマファイルの `output:` のほか、`SKILL.md` 本文の `json output-schema` コードフェンスにも置ける。フェンスにはスキーマファイルと同じフィールドの並びを JSON で書き、katabira はフェンスを指示文から除いて、そこから作った JSON Schema を指示文に加える。同じノードの出力定義を両方に書くとエラーにする。将来どちらか一方に寄せるかは未決である。A2A の複数 Part と raw の対応も、A2A 実装時に検討する。

## 初期の公開面

`katabira run` は入力を受けて一回実行する。`--tag` を省略すると全ノードを対象とする。`katabira serve` のエンドポイントは `katabira.yml` に複数定義でき、それぞれ `path`、`methods`、省略可能な `tag` と `input` を持つ。`input` があれば構造化 JSON 入力を必須とし、なければ自由な本文を受け取る。`methods` の既定は POST で、OPTIONS は共通に応答する。`tag` を省略すると全ノードを対象とする。すべてのエンドポイントの DAG を起動時に検証し、不成立なら `serve` は起動しない。エンドポイントは `invocation` で `async`（既定）と `sync` を選ぶ。`async` は受け付けたリクエストに 202 Accepted を返し、非同期で処理する。ローカルは goroutine、Lambda は Ridge と lambroutines internal extension を使う。`sync` は実行の終了を待って応答する。成功なら 200、失敗なら 500、キャンセルなら 503 を返す。レスポンス本文は既定で空とし、`response` の `content-type` と `body` テンプレートで決める。失敗とキャンセルの応答は常に空本文である。各エンドポイントは `auth` を必須とし、`bearer`・`basic`・`oidc` のいずれかで認証する。認証なしで公開するには `type: none` を明示する。A2A エンドポイントと共有 Artifact 機構は未実装である。

現在の CLI には、依存グラフを表示する `graph` と実行記録を片付ける `clean` もある。`graph` は注目ノードと深さを指定でき、表示ノードの description を示す。
