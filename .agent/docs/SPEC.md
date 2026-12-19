# n1 設計・要件仕様書 (SPEC.md)

- **対象フェーズ**: Phase 1 (MVP)
- **最終更新日**: 2026-12-10
- **ステータス**: 確定（実装着手可能）

---

## 1. プロダクト概要・設計思想

- **名称**: `n1`（Node 1 / All-in-One）および独立実行コマンド `n1x`
- **コンセプト**: Node.js のランタイム管理（nvm / fnm）とパッケージ管理（npm / pnpm）を単一バイナリに統合した、`uv` / `uvx` ライクな高速オールインワン CLI。
- **ターゲット環境**: Linux / WSL2 / macOS / Windows（`amd64` / `arm64`）。OS 標準の Node.js ランタイムに依存しない単一静的バイナリ。
- **実装言語・エコシステム**:
  - **Go**（開発環境: Go 1.27.4、`go.mod` モジュール: `github.com/tako-dayo8/n1`）
  - CLI フレームワーク（`spf13/cobra` 等）、TOML パーサ（`pelletier/go-toml/v2` 等）、SemVer（`Masterminds/semver/v3` 等）、並列制御（`golang.org/x/sync/errgroup`）など一般的な Go エコシステムを積極的に活用する。
- **将来拡張への設計原則**:
  - `Resolver`（依存解決）→ `Store`（取得・検証・展開）→ `Linker`（`node_modules` 配置）をインターフェースで明確に分離し、`n1.lock` を物理パス非依存の**論理依存グラフ**として設計する。これにより、Phase 1 のフラット（Hoisted）配置から Phase 2 以降の Strict（pnpm 型）配置への変更・選択式対応を破壊的変更なしで実現可能とする。

---

## 2. ディレクトリ・データ構造設計

### 2.1 グローバル領域（`~/.n1`）

環境変数 `N1_HOME` が設定されている場合はそのパスをルートとして使用する（未設定時は `<UserHomeDir>/.n1`）。

```text
~/.n1/                              # N1_HOME で変更可能
├── default-version                 # グローバルデフォルト Node バージョン（1行テキスト、例: 22.11.0）
├── bin/                            # ユーザーが PATH の先頭に通すディレクトリ
│   ├── n1                          # 本体バイナリ（Windows: n1.exe）
│   ├── n1x  -> n1                  # 独立実行コマンド（argv[0] == "n1x" で分岐）
│   └── node -> n1                  # 透過シム（argv[0] == "node" で分岐）
├── toolchains/                     # 展開済み Node.js 本体
│   └── node-v22.11.0-linux-x64/    # <dist-name>/ 配下にそのまま展開
│       └── bin/node                # (Windows: node.exe)
├── cache/
│   ├── node-index.json             # nodejs.org/dist/index.json キャッシュ（メタ情報・ETag付随可）
│   ├── metadata/                   # npm abbreviated metadata キャッシュ（ETag 管理）
│   │   └── <encoded-pkg>.json
│   ├── store/                      # 展開済みパッケージストア（ハードリンク元）
│   │   └── <encoded-pkg>@<version>/
│   └── x/                          # n1x 用の一時隔離環境キャッシュ
│       └── <encoded-pkg>@<version>/
└── tmp/                            # DL・アトミック展開用の一時作業領域（~/.n1 同一 FS 上）
```

**重要設計ルール**:
1. **スコープ付きパッケージのパス正規化 (`<encoded-pkg>`)**:
   - スコープなし: `lodash` → `lodash`
   - スコープあり: `@types/node` → `@types+node`（ファイルシステム上で階層衝突・Windows 禁止文字を避けるため `/` を `+` に置換。HTTP URL リクエスト時は `@types%2fnode` を使用）。
2. **アトミック展開の徹底**:
   - `toolchains/` および `cache/store/` への展開は必ず `~/.n1/tmp/<random>/` に対して行い、検証・展開が完全に成功した後に `os.Rename` で最終パスへ移動する。
   - `tmp/` を `~/.n1/` 配下に置くことで、Linux 等で `/tmp` (`tmpfs`) とホームディレクトリ間の `EXDEV`（クロスデバイス rename 失敗）を防ぐ。
   - 並列プロセスや並列 goroutine が同一パスへ同時に rename した結果すでに存在していた場合は、一時ディレクトリを削除して既存エントリを採用する（冪等性）。

### 2.2 プロジェクト領域

```text
<project-root>/
├── .node-version                   # n1 node use が書き込むバージョンピン（例: 22.11.0）
├── package.json                    # 標準 npm package.json
├── n1.lock                         # n1 独自ロックファイル（TOML 形式）
└── node_modules/                   # Hoisted レイアウト＋ハードリンク
    ├── .bin/                       # 実行可能コマンドリンク / Windows .cmd ラッパー
    ├── <pkg>/
    └── @<scope>/<pkg>/
```

### 2.3 環境変数一覧

| 環境変数 | デフォルト | 用途 |
| :--- | :--- | :--- |
| `N1_HOME` | `~/.n1` | グローバルデータ・キャッシュのルートディレクトリ |
| `N1_NODE_MIRROR` | `https://nodejs.org/dist` | Node.js 配布元 URL（モックテスト・ミラー切替用） |
| `N1_REGISTRY` | `https://registry.npmjs.org` | npm レジストリ URL（モックテスト・ミラー切替用） |
| `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` | Go 標準 (`http.ProxyFromEnvironment`) | プロキシ経由の通信 |

---

## 3. 機能要件（MVP：Phase 1）

### 3.1 A. ランタイム管理（Node.js Toolchain）

#### バージョン自動検出の優先順位

コマンド実行時、カレントディレクトリからルートディレクトリへ向かって親ディレクトリを順に探索し、以下の優先順位で最初に解決できたバージョンを採用する。

1. **`.node-version`**（探索した各ディレクトリで確認。先頭行をトリムし、先頭の `v` は任意として解釈）
2. **`.nvmrc`**（同ディレクトリに `.node-version` がない場合に確認。`lts/*` 等のエイリアスも解釈）
3. **`package.json` の `engines.node`**（SemVer レンジとして解釈し、インデックスから条件を満たす最新バージョンを選択。可能であれば LTS を優先し、該当 LTS がなければ最新リリースを採用）
4. **グローバルデフォルト**（`~/.n1/default-version`）
5. **未設定時フォールバック**: インデックスから**最新 LTS** を自動解決・取得して使用し、初回実行時にグローバルデフォルト（`~/.n1/default-version`）として自動保存する（`n1 node use -g <version>` で変更可能、stderr に初回のみ通知。デフォルトファイル書き込み失敗時はエラーにせずフォールバック通知のみ出力して実行を継続する）。

※ 探索は「ディレクトリ単位で `.node-version` → `.nvmrc` → `package.json` (`engines.node` が定義されている場合)」の順に行い、見つからなければ親ディレクトリへ遡る。全親ディレクトリで見つからなければ 4 → 5 へ進む。

#### バージョン指定構文

- 完全指定: `22.11.0`, `v22.11.0`（プレリリース版 `27.0.0-alpha.0.2.0` 等も明示的な完全指定でのみ取得可能）
- メジャー / マイナー部分指定: `22`, `22.11`（該当系列の最新**安定版**へ解決。プレリリース除外）
- エイリアス: `lts`, `lts/*`（最新 LTS）, `latest`（最新**安定版**リリース。プレリリース除外）
- SemVer レンジ（主に `engines.node`）: `>=18 <23`, `^20.10.0`, `~22.0.0` 等

#### ダウンロード・検証・展開仕様

- インデックス取得: `${N1_NODE_MIRROR}/index.json`（`~/.n1/cache/node-index.json` に ETag / TTL 付きキャッシュ。ローカル解決できない指定や `lts`/`latest` 解決時に更新確認）。
- OS / Arch マッピング:
  - `linux/amd64` → `linux-x64` (`.tar.gz`)
  - `linux/arm64` → `linux-arm64` (`.tar.gz`)
  - `darwin/amd64` → `darwin-x64` (`.tar.gz`)
  - `darwin/arm64` → `darwin-arm64` (`.tar.gz`)
  - `windows/amd64` → `win-x64` (`.zip`)
  - `windows/arm64` → `win-arm64` (`.zip`)
- 整合性検証: `${N1_NODE_MIRROR}/v<ver>/SHASUMS256.txt` を取得し、ダウンロードしたアーカイブの SHA-256 を検証。不一致時は即座に失敗させ破棄する。
- セキュリティ: 展開時に Zip Slip（`..` を含む不正パスや絶対パス）を検知・拒否する。
- 進捗表示: ダウンロード・SHA-256 検証・展開の進捗を `stderr` へ出力する（TTY 時はプログレスバー＋転送速度を単一行更新、非 TTY 時は `\r`/ANSI エスケープなしのクリーンなフェーズログ。既存インストール済みキャッシュヒット時は無出力）。

#### コマンド仕様

| コマンド | 動作仕様 |
| :--- | :--- |
| `n1 node use <version>` | 指定バージョンを解決し、未インストールなら取得・検証・展開する。カレントディレクトリの `.node-version` に解決済み厳密バージョン（例: `22.11.0`）を書き込む。 |
| `n1 node use -g <version>` / `--global` | 上記と同様に取得・展開し、`~/.n1/default-version` を更新する。 |
| `n1 node install <version...>` (`n1 node i <version...>`) | 指定された1つ以上の Node.js バージョン（例: `n1 node install 22 23 24 lts`）を順に解決・重複除外しながら取得・検証・展開する。`.node-version` や `~/.n1/default-version` は書き換えない（事前ダウンロード専用）。 |
| `n1 node list` (`n1 node ls`) `[--installed] [--lts] [--all]` | セクション分割表示（`Installed:` / `Available (latest per major):`）。`Installed:` にローカル導入済み一覧とアクティブ表示（`* v<ver> (active: <source>)`）および LTS 名を表示し、`Available:` に未導入のダウンロード可能版（デフォルトは v18 以降の各メジャー最新**安定版**、プレリリース除外・重複除外）を表示する。`--installed` でローカルのみ、`--lts` で LTS のみ、`--all` でプレリリースや過去の全パッチ版まで表示。オフライン時はローカル分を表示しつつオフライン注記を出す。 |
| `n1 setup [--no-modify-path]` | `~/.n1` の必要ディレクトリを作成し、`~/.n1/bin/` にシム（`node`, `n1x`、Step 3）を配置する。ユーザーのシェル（`bash` / `zsh` / `fish` / POSIX `.profile`、Windows はユーザー環境変数 `Path`）へ `~/.n1/bin` の PATH 設定を冪等に自動追記する（`--no-modify-path` 指定時は手動案内のみ表示）。 |

> **移行互換性（非推奨エイリアス・Phase 2 で廃止済み）**: Phase 1 では旧トップレベルコマンド `n1 use <version> [-g|--global]` を `n1 node use` への非推奨エイリアスとして維持し、実行時に `stderr` へ非推奨警告を出力して委譲していた（Phase 2 で完全廃止済み。詳細は [SPEC_PHASE2.md](./SPEC_PHASE2.md) を参照）。

---

### 3.2 B. パッケージ管理（npm レジストリ互換）

#### コマンド仕様

| コマンド | 動作仕様 |
| :--- | :--- |
| `n1 init [project-name] [-y]` | 最小限の `package.json`（`name`, `version`, `private`, `scripts`）を生成する。`project-name`（パス可）を指定した場合はそのディレクトリを作成してその中に生成し、省略時はカレントディレクトリに生成する。対象ディレクトリにすでに `package.json` が存在する場合は上書きせずエラーとする。 |
| `n1 add <pkg...> [-D\|--save-dev]` | 指定パッケージ（`<name>` または `<name>@<range-or-version>`）のメタデータを取得・解決し、`package.json`（`dependencies` または `-D` 時は `devDependencies`）へ追加する。依存ツリー全体を再解決して `n1.lock` を更新し、並列 DL＆展開＆リンクで `node_modules` を最新化する。 |
| `n1 install` (`n1 i`) `[--frozen-lockfile]` | プロジェクトの `node_modules` を構築する。<br>1. `n1.lock` が存在し、`package.json` の依存宣言（`dependencies` + `devDependencies`）と `[root]` スナップショットが一致していれば、ロック通り並列 DL＆リンクを実行。<br>2. `n1.lock` と `package.json` に差分がある、または `n1.lock` が存在しない場合：<br>　- 通常時: 自動で再解決し `n1.lock` を更新してから構築。<br>　- `--frozen-lockfile` 指定時: ロック不一致／欠損エラーとして終了コード 1 で終了。 |
| `n1 remove <pkg...>` (`n1 rm`) | `package.json` の `dependencies` / `devDependencies` から指定パッケージを削除し、依存グラフを再解決する。不要になった孤立間接依存も含めて `n1.lock` と `node_modules` から削除する。 |
| `n1 list` (`n1 ls`) | カレントプロジェクト（親探索で特定した `package.json`）の直接依存（`Dependencies:` / `DevDependencies:`）をパッケージ名昇順で一覧表示する。`n1.lock` が存在する場合は解決済みバージョン（`<name> <range> -> <resolved>`）を併記し、未解決・ロック不在時は `(not installed)` と表示する。依存が 0 件の場合は `Dependencies:` 配下に `(none)` を表示する（Phase 2 で `-g` / `--global` によるグローバルパッケージ一覧表示を拡張予定）。 |

#### レジストリ取得・キャッシュ・検証

- **Abbreviated Metadata**: リクエスト時に `Accept: application/vnd.npm.install-v1+json` ヘッダを付与し、最小限のバージョン・依存・dist 情報のみを取得して通信量を削減する。
- **ETag キャッシュ**: `~/.n1/cache/metadata/<encoded-pkg>.json` とメタ情報（ETag）を保存し、`If-None-Match` で `304 Not Modified` を活用する。
- **並列取得**: 依存解決後の未キャッシュ tarball は上限付き並列ワーカー（デフォルト最大 16 並列）でダウンロード・検証・展開する。
- **Integrity 検証**: メタデータの `dist.integrity`（SRI 形式: `sha512-...` 優先、未設定時は `dist.shasum` の SHA-1 フォールバック）で tarball を検証。不一致時は即エラー。
- **tarball 展開**: npm tarball は通常先頭に `package/`（または任意の1階層トップディレクトリ）を含むため、先頭1階層をストリップして `~/.n1/cache/store/<encoded-pkg>@<version>/` へアトミック展開する（Zip Slip 対策必須）。

#### 依存解決（Resolver）と互換ライン（MVP）

- 解決対象: `dependencies` およびルートプロジェクトの `devDependencies`（間接依存の `devDependencies` は解決対象外）。
- 同一パッケージの複数バージョン共存を許可する（npm 互換の依存ツリー構築）。
- 循環依存（A → B → A）で無限ループしないよう、解決済みノードの訪問管理を行う。
- **MVP 互換ライン（確定）**:
  - `bin` フィールドの展開・実行可能リンク生成は **MVP 必須**。
  - `optionalDependencies`（`os`/`cpu`/`libc` フィルタ含む）の解決は **Phase 2 追加仕様として対応**（[SPEC_PHASE2.md §6](./SPEC_PHASE2.md)。MVP では未対応で `tsx` / `esbuild` 等が動作しなかったため）。`peerDependencies` の自動解決は引き続き **Phase 3 以降（MVP スコープ外）**。

#### `node_modules` 配置（Linker）と `.bin` 生成

- **インターフェース分離**: `Linker` インターフェースを定義し、Phase 1 では `HoistedLinker` を実装する。
- **Hoisted 配置ルール**:
  - 依存グラフから各パッケージの最適配置先を決定：トップレベル `node_modules/<pkg>` に最も多く参照される（またはルート直接依存の）バージョンを配置（Hoist）する。
  - バージョン衝突が発生した依存のみ、親パッケージ配下の `node_modules/<parent>/node_modules/<dep>` へネスト配置する。
  - `cache/store/<encoded-pkg>@<version>/` から展開先へファイル単位で**ハードリンク (`os.Link`)** を張る。異なるファイルシステム跨ぎ（`EXDEV` 等）やリンク不可環境のみファイルコピーへフォールバックする。
- **`.bin` 生成ルール**:
  - 各パッケージの `package.json` の `bin` フィールド（文字列の場合はパッケージ名の末尾パーツをコマンド名、マップの場合はキーをコマンド名）を読み取る。
  - Unix 系: `node_modules/.bin/<cmd>` へ相対シンボリックリンクを作成し、実体ファイルに実行権限（`+x`）を付与する。
  - Windows: `node_modules/.bin/<cmd>.cmd` ラッパースクリプトを生成し、`node` 経由で対象スクリプトを実行できるようにする。

---

### 3.3 C. 実行・シム（Shim）および `n1x` 機構

#### `argv[0]` 透過ディスパッチ

単一バイナリ `n1` は起動時の `os.Args[0]` のベース名（大文字小文字無視・`.exe` 除去）で動作を分岐する。

| 呼び出し名 (`argv[0]`) | 動作 |
| :--- | :--- |
| `node` | アクティブな Node.js バージョンを自動検出（未導入なら自動取得）し、実 `node` バイナリへ引数・標準入出力・環境変数をそのまま引き渡す。<br>- Unix: `syscall.Exec` によるプロセス置換（オーバーヘッド・シグナル問題を回避）。<br>- Windows: 子プロセスとして起動し、終了コードを透過返却。 |
| `n1x` | パッケージ即実行ハンドラを起動する（`n1 x` サブコマンドと同一実装を共有）。 |
| `n1`（その他） | 通常の Cobra CLI を実行する。 |

※ 透過シムは `node` のみ提供し、`npx` / `npm` / `corepack` のシムは作成しない。
※ Windows での `~/.n1/bin/node.exe`・`n1x.exe` 生成は、権限不要な `os.Link`（ハードリンク）を試行し、失敗時はバイナリコピーで配置する（Unix はシンボリックリンク）。

#### `n1 run <script> [args...]`

- カレントディレクトリ（または親探索で特定したプロジェクトルート）の `package.json` から `scripts[<script>]` を読み取り、プロジェクトルートを作業ディレクトリとして実行する。
- 引数なし（`n1 run`）の場合は利用可能な `scripts` 一覧を表示する。
- 実行時の `PATH` 先頭に以下を追加する：
  1. `<project-root>/node_modules/.bin`
  2. 解決済み Node.js の `bin/` ディレクトリ（Windows はツールチェーンルートディレクトリ）
- 実行シェル: Unix は `sh -c "<cmd>"`、Windows は `cmd /d /s /c "<cmd>"`。
- 追加引数（`n1 run build -- --watch` 等）はコマンド末尾へ適切にエスケープ／連結して渡す。
- 終了コードは子プロセスの終了コードをそのまま透過返却する。
- `pre<script>` / `post<script>` フックの自動実行は MVP スコープ外。

#### `n1x <pkg>[@<version>] [args...]`（および `n1 x`）

- 構文: `n1x <pkg>[@<version>] [args...]`（例: `n1x cowsay hello`, `n1x typescript@5.7.2 --version`, `n1x @biomejs/biome check`）
- 実行フロー:
  1. バージョン指定が無く、かつカレントプロジェクトの `node_modules/.bin/<pkg>` が存在する場合は、ローカルのバイナリを優先実行する。
  2. それ以外の場合、`~/.n1/cache/x/<encoded-pkg>@<resolved-version>/` に一時環境を構築（すでに構築済みなら再利用）し、その `node_modules/.bin/` から対象コマンドを特定して実行する。
  3. 実行時は選択中 Node.js に `PATH` を通し、標準入出力と終了コードをそのまま透過する。

---

## 4. ロックファイル仕様（`n1.lock` — TOML 形式）

`n1.lock` は人間が読みやすく Git 差分が安定する **TOML 形式**を採用し、`node_modules` の物理レイアウトに依存しない**論理依存グラフ**を記録する。

### 4.1 スキーマ例

```toml
lockfile_version = 1

[root]
name = "my-app"

[root.dependencies]
express = "^4.21.0"

[root.dev_dependencies]
typescript = "^5.7.0"

[[packages]]
name = "accepts"
version = "1.3.8"
resolved = "https://registry.npmjs.org/accepts/-/accepts-1.3.8.tgz"
integrity = "sha512-PYAthTa2m2VKxuvSD3DPC/Gy+U+sOA1LAuT8mkmRuvw+NACSaeXEQ+NHcVF7rONl6qcaxV3Uuemwawk+7+SJLw=="

[packages.dependencies]
mime-types = "2.1.35"
negotiator = "0.6.3"

[[packages]]
name = "typescript"
version = "5.7.2"
resolved = "https://registry.npmjs.org/typescript/-/typescript-5.7.2.tgz"
integrity = "sha512-..."

[packages.bin]
tsc = "bin/tsc"
tsserver = "bin/tsserver"
```

### 4.2 決定性（Determinism）ルール

- `[[packages]]` は `name` 昇順 → 同一名なら `version`（SemVer）昇順で必ずソートして出力する。
- `[root.dependencies]`, `[root.dev_dependencies]`, `[packages.dependencies]`, `[packages.bin]` の各マップキーも昇順ソートする。
- `[packages.dependencies]` の値は SemVer レンジではなく、その親が解決した**厳密なバージョン文字列**（例: `"2.1.35"`）を記録する。これにより `n1 install` 時はレジストリへ問い合わせずに依存グラフを完全復元できる。
- ルート直下の解決結果（レンジ → 厳密バージョン）も `[root.resolved]` として記録するか、ルートの仮想パッケージとして表現する（実装詳細設計で `[root.resolved]` マップを保持し、`package.json` との差分検知は `[root.dependencies]` / `[root.dev_dependencies]` の厳密一致で行う）。

---

## 5. スコープ外（MVP Phase 1 では実装しないもの）

エージェントによる過剰設計・バグ混入を防ぐため、以下は **MVP で明示的に実装禁止・対象外** とする。

1. **Monorepo / Workspaces 対応**（`package.json` の `workspaces` フィールド）
2. **ライフサイクルスクリプトの自動実行**（`preinstall`, `install`, `postinstall`, `prepare` 等）および `n1 run` の `pre<script>` / `post<script>` 自動フック
3. **`optionalDependencies`（`os`/`cpu`/`libc` フィルタ含む）および `peerDependencies` の自動解決**（`optionalDependencies` は Phase 2 追加仕様 [SPEC_PHASE2.md §6](./SPEC_PHASE2.md) で対応、`peerDependencies` は Phase 3 以降）
4. **他ツールロックファイル互換**（`package-lock.json`, `pnpm-lock.yaml`, `yarn.lock` の読み込み・書き出し）
5. **プライベートレジストリ認証**（`.npmrc` パース、認証トークン処理）
6. **`npx` / `npm` / `corepack` の透過シム**（透過シムは `node` のみ、即実行は `n1x`）
7. **Strict（pnpm 型）`node_modules` レイアウト実装**（Phase 2 以降で `Linker` 実装追加により対応）

---

## 6. Go パッケージ構成（推奨アーキテクチャ）

マルチエージェント開発（[coding-workflow.md](./coding-workflow.md)）で並列実装と独立テストを行いやすいよう、責務境界をパッケージ単位で分割する。

```text
/home/kota/dev/n1/
├── cmd/n1/main.go                  # エントリポイント（argv[0] シム判定 → CLI 起動）
├── internal/
│   ├── config/                     # N1_HOME, ミラー/レジストリURL, パス解決, ディレクトリ初期化
│   ├── cli/                        # Cobra コマンド定義（node {use,list,install}, setup, init, add, install, remove, list, run, x, 非推奨 use）
│   ├── shim/                       # argv[0] 判定、Unix exec / Windows 子プロセス実行、シム生成
│   ├── toolchain/                  # Node index 取得、バージョン自動検出、DL/SHA256検証/展開、list/use
│   ├── project/                    # package.json 読み書き、プロジェクトルート探索
│   ├── registry/                   # npm abbreviated metadata 取得、ETag キャッシュ、tarball DL
│   ├── resolver/                   # SemVer 解決、依存グラフ構築、循環依存ハンドリング
│   ├── lockfile/                   # n1.lock (TOML) 読み書き、ソート正規化、package.json 差分判定
│   ├── store/                      # tarball SRI 検証、Zip Slip 防御、アトミック展開
│   ├── linker/                     # Linker インターフェース、HoistedLinker、ハードリンク/コピー、.bin 生成
│   └── runner/                     # n1 run（scripts 実行）、n1x（一時キャッシュ構築＆バイナリ実行）
├── go.mod
└── go.sum
```

---

## 7. 実装マイルストーン（段階的デリバリ計画）

各ステップ単位で「事前設計 → 並列実装・レビュー・独立テスト → 統合ゲート」を回し、全テスト通過を確認してから次ステップへ進む。

### Step 1: CLI 骨格 & 設定・初期化基盤
- **対象パッケージ**: `cmd/n1`, `internal/config`, `internal/cli`, `internal/project`
- **実装内容**:
  - `go.mod` 初期化（`github.com/tako-dayo8/n1`）と Cobra ベースのサブコマンド骨格（`setup`, `use`, `list`, `init`, `add`, `install`, `remove`, `run`, `x`, `--version`）
  - `N1_HOME` および `~/.n1/` 配下のディレクトリ構造初期化（`bin/`, `toolchains/`, `cache/`, `tmp/`）
  - `n1 init [-y]` による最小 `package.json` 生成と、親方向プロジェクトルート探索
- **完了条件 (DoD)**:
  - `n1 --help`, `n1 setup`, `n1 init` が動作し、`N1_HOME` を一時ディレクトリに差し替えた単体・結合テストが全件パスする。

### Step 2: Toolchain 管理（Node.js 取得・バージョン検出・切替）
- **対象パッケージ**: `internal/toolchain`, `internal/cli` (`use`, `list`)
- **実装内容**:
  - `${N1_NODE_MIRROR}/index.json` 取得・キャッシュ、`SHASUMS256.txt` 検証、`.tar.gz` / `.zip` の Zip Slip 防御付きアトミック展開
  - バージョン解決（厳密・部分指定・`lts`/`latest`・SemVer レンジ）
  - 優先順位付き自動検出（`.node-version` → `.nvmrc` → `package.json engines.node` → `~/.n1/default-version` → 最新 LTS）
  - `n1 node use <ver>`（`-g` 対応）および `n1 node list`（Phase 1 移行用の非推奨エイリアス `n1 use` を含む。Phase 2 で廃止済み）
- **完了条件 (DoD)**:
  - ローカル HTTP モックサーバー（`N1_NODE_MIRROR`）を用いたテストで、ダウンロード・SHA256 検証失敗時の拒否・アトミック展開・優先順位検出・`use`/`list` が全件パスする。

### Step 3: 透過シム基盤（`node`, `n1x` ディスパッチ）
- **対象パッケージ**: `internal/shim`, `cmd/n1`
- **実装内容**:
  - `n1 setup` での `~/.n1/bin/node`・`~/.n1/bin/n1x` シム生成（Unix: symlink、Windows: hardlink → copy フォールバック）
  - `argv[0]` 判定ロジック（`node` / `n1x` / `n1`）
  - `node` シム実行時の自動バージョン検出（未導入なら自動取得）→ プロセス引き渡し（Unix: `syscall.Exec`、Windows: 子プロセス＋終了コード透過）
- **完了条件 (DoD)**:
  - `node -v` をシム経由で呼び出した際、プロジェクトの `.node-version` に応じたバイナリへ透過ルーティングされ、引数・標準入出力・終了コードが正確に伝播することをテストで確認。

### Step 4: Registry・Resolver・Lockfile・Store・HoistedLinker（パッケージ管理コア）
- **対象パッケージ**: `internal/registry`, `internal/resolver`, `internal/lockfile`, `internal/store`, `internal/linker`, `internal/cli` (`add`, `install`, `remove`)
- **実装内容**:
  - npm abbreviated metadata 並列取得＋ ETag キャッシュ、スコープ付きパッケージ URL エンコード
  - SemVer 解決・複数バージョン共存対応・循環依存対応の論理依存グラフ構築
  - `n1.lock`（TOML 形式・決定論的ソート・`[root]` 差分検知・`--frozen-lockfile`）
  - tarball の SRI integrity 検証・先頭階層ストリップ・Zip Slip 防御・アトミック展開
  - `Linker` インターフェースと `HoistedLinker`（衝突ネスト配置、ハードリンク＋コピーフォールバック、`.bin` 生成）
  - `n1 add`（`-D` 対応）, `n1 install` (`i`, `--frozen-lockfile`), `n1 remove` (`rm`, 孤立依存掃除含む)
- **完了条件 (DoD)**:
  - ローカルモック npm レジストリ（`N1_REGISTRY`）上で、単体依存・スコープ付きパッケージ・バージョン衝突ネスト・循環依存・`.bin` 生成・`--frozen-lockfile` エラー・`remove` 時の孤立依存削除まで全テストがパスする。

### Step 5: Task Runner & `n1x`（実行環境統合）
- **対象パッケージ**: `internal/runner`, `internal/cli` (`run`, `x`), `internal/shim` (`n1x` 接続)
- **実装内容**:
  - `n1 run <script> [args...]`（`PATH` に `node_modules/.bin` と選択中 Node を先頭追加、引数なし時の一覧表示、終了コード透過）
  - `n1x <pkg>[@<ver>] [args...]` および `n1 x`（ローカル `node_modules/.bin` 優先 → 未存在時は `~/.n1/cache/x/` へ一時インストール＆実行）
  - エンドツーエンド結合テスト（`n1 init` → `n1 node use` → `n1 add` → `n1 list` → `n1 run` → `n1x` → `node` シムの一連フロー）
- **完了条件 (DoD)**:
  - 全マイルストーンを通じた結合テストと `go test -race ./...` がクリーンに通過し、クロスコンパイル（`linux`, `darwin`, `windows`）のビルド成功を確認する。
