# n1

[![Release](https://img.shields.io/github/v/release/tako-dayo8/n1)](https://github.com/tako-dayo8/n1/releases/latest)
[![CI](https://github.com/tako-dayo8/n1/actions/workflows/ci.yml/badge.svg)](https://github.com/tako-dayo8/n1/actions/workflows/ci.yml)
[![License](https://img.shields.io/github/license/tako-dayo8/n1)](./LICENSE)

[English](./README.md) | [日本語](./README_JA.md)

Node.js のランタイム管理（nvm / fnm）とパッケージ管理（npm / pnpm）を単一バイナリに統合した、`uv` / `uvx` ライクな高速オールインワン CLI です。

---

## 主な特徴

- **単一バイナリ・Node.js 非依存**: Go 製の単一静的バイナリ。OS に Node.js が入っていない環境でも単体で動作します（Linux / WSL2 / macOS / Windows の `amd64` / `arm64` 対応）。
- **透過 `node` / `npm` / `npx` シムとバージョン自動切替**: `.node-version` / `.nvmrc` / `package.json` (`engines.node`) を親ディレクトリ方向へ探索し、プロジェクトに応じた Node.js を自動解決・自動取得します。`npm` / `npx` もアクティブな Node.js ツールチェーン同梱版を透過実行します（Unix 系では `syscall.Exec` によるプロセス置換でオーバーヘッドを抑えます）。
- **高速パッケージ管理**: npm Abbreviated Metadata + ETag キャッシュ、並列ダウンロード、グローバルストア（`~/.n1/cache/store`）からのハードリンク配置により高速に `node_modules` を構築します。
- **プラットフォーム対応 `optionalDependencies`**: `os` / `cpu` / `libc` フィルタ付きで `optionalDependencies` を解決し、`esbuild`・`tsx`・`vite`・`rollup`・`@biomejs/biome` などのネイティブバイナリ系ツールがクロスプラットフォームな単一 `n1.lock` を共有したまま各 OS でそのまま動作します。
- **`peerDependencies` 自動解決**: pnpm / Bun 方式で必須 `peerDependencies` を自動解決・インストールします（`package.json` は書き換えません）。`peerDependenciesMeta` で `optional: true` とされた peer は自動導入せず、既存依存とのバージョン不一致時はインストールを止めずに警告を出力します。
- **決定論的な TOML ロックファイル (`n1.lock` v3)**: `optionalDependencies` や `peerDependencies` メタデータを含むクロスプラットフォームな論理依存グラフを、人間が読みやすく Git 差分が安定する TOML 形式で記録します（`--frozen-lockfile` 対応）。
- **依存管理・キャッシュ管理・環境診断**: `n1 update`、`n1 outdated`、`n1 audit`（`--fix` / `--force` / `--dry-run` 対応）、ツールチェーンやグローバル領域を保護する `n1 cache`、高速オフライン診断の `n1 doctor`（`--fix` / `--online` 対応）を標準内蔵しています。
- **タスクランナー & 独立即実行 (`n1 run` / `n1x`)**: `package.json` の `scripts` 実行に加え、`uvx` 風の独立コマンド `n1x`（`n1 x`）でパッケージ CLI を即実行できます。
- **隔離グローバルパッケージ (`-g`) & 自己アップデート (`n1 upgrade`)**: `uv tool` 方式のパッケージ単位隔離（`~/.n1/global/packages/`）と予約シム保護（`n1`・`n1x`・`node`・`npm`・`npx`）でグローバル CLI ツールの導入・更新・更新確認を安全に行え、`n1` 本体も SHA-256 検証付きでインプレース更新できます。
- **安全性重視の配布物検証**: `n1` 本体・Node.js アーカイブの SHA-256 検証、npm tarball の SRI（SHA-512 / SHA-1）検証、Zip Slip 防御、同一ファイルシステム上でのアトミック展開を徹底しています。

---

## インストール & セットアップ

### ワンライナーインストーラ（推奨・Go / Node.js 不要）

**macOS / Linux / WSL2:**

```bash
curl -LsSf https://github.com/tako-dayo8/n1/releases/latest/download/install.sh | sh
```

**Windows (PowerShell):**

```powershell
powershell -ExecutionPolicy ByPass -c "irm https://github.com/tako-dayo8/n1/releases/latest/download/install.ps1 | iex"
```

インストーラは `SHA256SUMS.txt` を用いてアーカイブの SHA-256 チェックサムを検証した上で、静的バイナリを `~/.n1/bin/`（Windows は `%USERPROFILE%\.n1\bin\`）へ配置し、`n1 setup`（`node` / `n1x` / `npm` / `npx` シム生成および `PATH` 設定）まで自動で実行します。完了後はシェルを再読み込みするだけで利用できます。

#### インストーラのオプション

実行時に以下の環境変数を指定してインストール動作をカスタマイズできます：

| 環境変数 | デフォルト | 用途 |
| :--- | :--- | :--- |
| `N1_VERSION` | `latest` | インストールするバージョン（例: `latest`, `v0.2.0`, `0.2.0`） |
| `N1_HOME` | `~/.n1`（Windows: `%USERPROFILE%\.n1`） | インストール先ルートディレクトリ（バイナリは `<N1_HOME>/bin/` に配置） |
| `N1_NO_MODIFY_PATH` | 未設定（`0`） | `1` または `true` を指定すると `n1 setup --no-modify-path` を実行し、シェル設定の自動変更を抑止 |

例（バージョンを指定し、シェル設定ファイルを自動変更せずにインストールする場合）：

```bash
# macOS / Linux / WSL2
curl -LsSf https://github.com/tako-dayo8/n1/releases/latest/download/install.sh | N1_VERSION=v0.2.0 N1_NO_MODIFY_PATH=1 sh
```

```powershell
# Windows (PowerShell)
$env:N1_VERSION = "v0.2.0"
$env:N1_NO_MODIFY_PATH = "1"
powershell -ExecutionPolicy ByPass -c "irm https://github.com/tako-dayo8/n1/releases/latest/download/install.ps1 | iex"
```

### 手動ダウンロード（GitHub Releases）

Linux / macOS / Windows（`amd64` / `arm64`）向けの事前ビルド済み静的アーカイブおよび `SHA256SUMS.txt` は [GitHub Releases](https://github.com/tako-dayo8/n1/releases) から直接ダウンロードできます。アーカイブ内の `n1`（`n1.exe`）を展開して `~/.n1/bin/`（または `PATH` の通ったディレクトリ）に配置したあと、`n1 setup` を実行してください。

### Go でのインストール（Go 1.27+）

```bash
go install github.com/tako-dayo8/n1/cmd/n1@latest
```

### 初期セットアップ（手動配置 / `go install` 利用時）

手動ダウンロードまたは `go install` で導入した場合は、続けて `n1 setup` を実行してください（ワンライナーインストーラ利用時は自動実行されます）：

```bash
n1 setup
```

`n1 setup` は以下を冪等に実行します：

1. `~/.n1/` 配下の必要ディレクトリを作成
2. `~/.n1/bin/` に透過シム（`node`, `n1x`, `npm`, `npx`）を配置
3. 使用中のシェル設定（`bash` / `zsh` / `fish` / `.profile`、Windows はユーザー環境変数 `Path`）へ `~/.n1/bin` を追記

シェル設定ファイルを自動変更したくない場合は `--no-modify-path` を指定してください：

```bash
n1 setup --no-modify-path
```

---

## クイックスタート

ワンライナーインストーラで導入した場合は、シェルを再読み込みしてから始められます（手動配置または `go install` の場合は先に `n1 setup` を実行してください）。

```bash
# 1. 新規プロジェクトを作成
n1 init my-app
cd my-app

# 2. Node.js バージョンをピン留め（未導入なら自動取得）
n1 node use 22
node -v
npm -v

# 3. パッケージを追加（package.json / n1.lock / node_modules を更新）
n1 add express
n1 add -D typescript

# 4. package.json の scripts を実行
n1 run build

# 5. パッケージバイナリを即実行（n1x または n1 x）
n1x cowsay "hello n1"
n1x typescript@5.7.2 --version
```

---

## コマンドリファレンス

### 初期設定・アップデート・プロジェクト作成

| コマンド | 説明 |
| :--- | :--- |
| `n1 setup [--no-modify-path]` | `~/.n1` 初期化、`node`/`n1x`/`npm`/`npx` シム生成、シェル PATH 設定 |
| `n1 upgrade [version] [--check]` | `n1` 本体を最新または指定バージョンへ自己アップデート（SHA-256 検証とシム再同期を実施。`--check` は更新確認のみ） |
| `n1 init [project-name] [-y]` | 最小限の `package.json` を生成（`project-name` 指定時はディレクトリを自動作成） |

### Node.js ランタイム管理

| コマンド | 説明 |
| :--- | :--- |
| `n1 node use <version>` | 指定バージョンを取得・展開し、カレントディレクトリの `.node-version` にピン留め |
| `n1 node use -g <version>` (`--global`) | 指定バージョンを取得・展開し、グローバルデフォルト（`~/.n1/default-version`）を更新 |
| `n1 node install <version...>` (`n1 node i`) | 1つ以上の Node.js バージョンを切り替えずに事前ダウンロード・展開（例: `n1 node install 22 24 lts`） |
| `n1 node uninstall <version...> [-f\|--force]` (`n1 node rm`, `n1 node remove`) | ローカル導入済みの Node.js バージョンを 1 つ以上削除（アクティブ／グローバルデフォルトは保護され、`-f`/`--force` 指定時のみ削除可能） |
| `n1 node list` (`n1 node ls`) `[--installed] [--lts] [--all]` | 導入済み（`Installed:`）と取得可能（`Available:`）な Node.js バージョン一覧を表示 |

### パッケージ管理

| コマンド | 説明 |
| :--- | :--- |
| `n1 add <pkg...> [-D\|--save-dev] [-g\|--global]` | パッケージ（必須 `peerDependencies` を含む）を解決し `package.json`・`n1.lock`・`node_modules` を更新（`-g`/`--global` 指定時は `uv tool` 方式で `~/.n1/global/packages/` 配下にパッケージ単位で隔離導入し、公開 `bin` コマンドを `~/.n1/bin/` に配置。`-D` との併用不可） |
| `n1 install` (`n1 i`) `[--frozen-lockfile]` | `n1.lock` / `package.json` から `node_modules` を構築（`--frozen-lockfile` はロック欠損・旧スキーマ・不一致時に失敗） |
| `n1 remove <pkg...> [-g\|--global]` (`n1 rm`) | 指定パッケージと孤立した間接依存を `package.json`・`n1.lock`・`node_modules` から削除（`-g`/`--global` 指定時はグローバル導入済みパッケージと公開コマンドを削除） |
| `n1 update [pkg...] [--latest] [-g\|--global]` | 宣言済み SemVer レンジ内で依存を最新化（`package.json` 不変）。`--latest` 指定時は `package.json` のレンジも最新安定版へ引き上げ。`-g`/`--global` 指定時はグローバル導入済みパッケージを最新安定版へ更新（`up` エイリアスなし） |
| `n1 outdated [pkg...] [-g\|--global] [--json]` | プロジェクトの直接依存（`Current` / `Wanted` / `Latest` / `Type`）またはグローバルパッケージ（`-g`/`--global`）の更新有無を表示。更新可能なパッケージがあっても終了コードは常に `0`（`--json` 対応） |
| `n1 audit [--audit-level <low\|moderate\|high\|critical>] [--fix [--force] [--dry-run]] [--json]` | `n1.lock` を npm Bulk Advisory API で検査し、`--audit-level`（デフォルト `low`）以上の脆弱性があれば終了コード `1` を返す。`--fix` で許可レンジ内の脆弱性を自動修正（`package.json` 不変）、`--fix --force` で直接依存のメジャー更新を許可（`package.json` 更新）、`--fix --dry-run` で実ファイルを変更せず修正予定をプレビュー |
| `n1 list [-g\|--global]` (`n1 ls`) | プロジェクトの直接依存（`dependencies` / `devDependencies` / `optionalDependencies` / `peerDependencies`）と `n1.lock` の解決済みバージョン一覧を表示（`-g`/`--global` 指定時はプロジェクト外でもグローバル導入済みパッケージと公開コマンド一覧を表示） |

> **グローバルパッケージの隔離**: `-g` で導入したパッケージは `~/.n1/global/packages/` 配下にパッケージ単位で隔離されるため依存衝突が起きず、対象パッケージ自身の `bin` コマンドのみ `~/.n1/bin/` に公開されます（予約名 `n1`・`n1x`・`node`・`npm`・`npx` は上書き不可）。
>
> **`peerDependencies` の自動解決**: 依存パッケージおよびルート `package.json` の必須 `peerDependencies` を自動解決し、`package.json` を書き換えることなく `node_modules` と `n1.lock` に反映します。`peerDependenciesMeta.<pkg>.optional: true` が指定された peer は自動導入せず、既存依存とのバージョン不一致時はインストールを中断せず `stderr` へ警告を出力します。

### スクリプト実行・シム

| コマンド | 説明 |
| :--- | :--- |
| `n1 run [script] [args...]` | `package.json` の `scripts` を実行（引数なしで一覧表示、`--` 以降の追加引数対応） |
| `n1x <pkg>[@<version>] [args...]` (`n1 x`) | ローカル `node_modules/.bin` を優先実行し、未存在またはバージョン指定時は隔離キャッシュ経由で即実行 |
| `node [args...]` | 透過シム。プロジェクトに応じた Node.js を自動検出し、引数・入出力・終了コードをそのまま引き渡して実行 |
| `npm [args...]` | 透過シム。アクティブな Node.js ツールチェーン同梱の `npm-cli.js` を実 `node` バイナリ経由で実行し、引数・入出力・終了コードをそのまま引き渡す |
| `npx [args...]` | 透過シム。アクティブな Node.js ツールチェーン同梱の `npx-cli.js` を実 `node` バイナリ経由で実行し、引数・入出力・終了コードをそのまま引き渡す |

> **Note**: 透過シムは `node`・`n1x`・`npm`・`npx` を生成します（`npm` / `npx` はアクティブな Node.js ツールチェーン同梱版を直接透過実行します）。`pnpm` / `yarn` / `corepack` のシムは作成しません。

### キャッシュ管理・環境診断

| コマンド | 説明 |
| :--- | :--- |
| `n1 cache dir` | キャッシュルートディレクトリ（`~/.n1/cache`）の絶対パスを出力 |
| `n1 cache status [--json]` | 管理対象の 5 領域（`metadata`, `store`, `x`, `node-index`, `tmp`）ごとのエントリ数・使用容量と合計を表示 |
| `n1 cache clean [target...] [--dry-run]` | 全管理キャッシュ領域、または指定したターゲット（`metadata`, `store`, `x`, `node-index`, `tmp`）を削除。`--dry-run` で実削除せず解放予定容量をプレビュー。保護領域（`toolchains/`・`global/`・`bin/`・`default-version`）は一切削除しない |
| `n1 doctor [--fix] [--online] [--json]` | 高速オフライン環境診断（`home`, `path`, `shims`, `node`, `global`, `tmp`, `project`）を実行。`--fix` で欠損ディレクトリ作成・シム／グローバルリンク修復・残留 `tmp` 掃除を安全に実行し、`--online` で Node.js ミラーと npm レジストリの疎通確認を追加実行（`fail` が残る場合のみ終了コード `1`） |

---

## Node.js バージョン自動検出

`node` / `npm` / `npx` シム、`n1 run`、`n1x`、`n1 node list` 実行時、カレントディレクトリから親ディレクトリ方向へ以下の優先順位でバージョンを検出します：

1. **`.node-version`**（先頭行を読み取り、先頭の `v` は任意）
2. **`.nvmrc`**（`lts/*` などのエイリアス対応）
3. **`package.json` の `engines.node`**（SemVer レンジから適合する最新 LTS、該当 LTS がなければ最新安定版を選択）
4. **グローバルデフォルト**（`~/.n1/default-version`、`n1 node use -g` で設定）
5. **未設定時フォールバック**: 最新 LTS を自動解決・取得し、初回実行時にグローバルデフォルト（`~/.n1/default-version`）として自動保存する（`n1 node use -g <version>` で変更可能、stderr に初回のみ通知）

各ディレクトリ内で 1 → 2 → 3 の順に確認し、見つからなければ親ディレクトリへ遡ります。

### 指定可能なバージョン構文

- 完全指定: `22.11.0`, `v22.11.0`（プレリリース版は明示的な完全指定でのみ取得可能）
- メジャー / マイナー指定: `22`, `22.11`（該当系列の最新安定版）
- エイリアス: `lts`, `lts/*`（最新 LTS）, `latest`（最新安定版）
- SemVer レンジ（主に `engines.node`）: `>=18 <23`, `^20.10.0`, `~22.0.0` など

---

## `n1.lock`（TOML ロックファイル）

`n1.lock`（`lockfile_version = 3`）は、`node_modules` の物理配置や生成元 OS に依存しない**クロスプラットフォームな論理依存グラフ**を TOML 形式で記録します。全プラットフォーム分の `optionalDependencies` をメタデータ（`optional`・`os`・`cpu`・`libc`・`optional_dependencies`）付きで保持するほか、解決済み `peerDependencies`（およびルートの `peer_dependencies` / `peer_dependencies_meta`）もグラフに記録します。インストール時には現在のホスト環境へ適合するパッケージのみをダウンロード・配置し、パッケージ配列と各マップキーは常にソート正規化されるため、環境を跨いでも再現性が高く Git 差分が最小限に抑えられます。

```toml
lockfile_version = 3

[root]
name = "my-app"

[root.dependencies]
react-dom = "^19.0.0"
tsx = "^4.19.0"

[root.dev_dependencies]
typescript = "^5.7.0"

[root.resolved]
react = "19.1.0"
react-dom = "19.1.0"
tsx = "4.19.2"
typescript = "5.7.2"

[[packages]]
name = "@esbuild/linux-x64"
version = "0.28.2"
resolved = "https://registry.npmjs.org/@esbuild/linux-x64/-/linux-x64-0.28.2.tgz"
integrity = "sha512-..."
optional = true
os = ["linux"]
cpu = ["x64"]

[[packages]]
name = "esbuild"
version = "0.28.2"
resolved = "https://registry.npmjs.org/esbuild/-/esbuild-0.28.2.tgz"
integrity = "sha512-..."

[packages.bin]
esbuild = "bin/esbuild"

[packages.optional_dependencies]
"@esbuild/darwin-arm64" = "0.28.2"
"@esbuild/linux-x64" = "0.28.2"
"@esbuild/win32-x64" = "0.28.2"

[[packages]]
name = "react-dom"
version = "19.1.0"
resolved = "https://registry.npmjs.org/react-dom/-/react-dom-19.1.0.tgz"
integrity = "sha512-..."

[packages.peer_dependencies]
react = "19.1.0"
```

> **`lockfile_version = 1` / `2` からの移行**: 旧 v1 / v2 形式の `n1.lock` に対して `n1 install`（`--frozen-lockfile` なし）を実行すると、`optionalDependencies` および `peerDependencies` 情報を含む v3 形式へ自動的に再生成されます。`--frozen-lockfile` 指定時は再生成を案内してエラー終了します。

---

## ディレクトリ構成 & 環境変数

### `~/.n1` 構成

```text
~/.n1/                              # N1_HOME で変更可能
├── default-version                 # グローバルデフォルト Node バージョン
├── bin/                            # PATH に追加するディレクトリ
│   ├── n1                          # 本体バイナリ
│   ├── n1x  -> n1                  # 独立実行コマンド
│   ├── node -> n1                  # 透過 Node.js シム
│   ├── npm  -> n1                  # 透過 npm シム（同梱版実行）
│   ├── npx  -> n1                  # 透過 npx シム（同梱版実行）
│   └── <cmd>                       # グローバルパッケージの公開コマンド（Windows: <cmd>.cmd）
├── global/
│   ├── packages.toml               # 導入済みグローバルパッケージのマニフェスト（TOML）
│   └── packages/
│       └── <encoded-pkg>/          # パッケージ単位の隔離環境（n1.lock + node_modules）
├── toolchains/                     # 展開済み Node.js ツールチェーン
├── cache/
│   ├── node-index.json             # Node.js リリース一覧キャッシュ
│   ├── metadata/                   # npm abbreviated metadata (ETag キャッシュ)
│   ├── store/                      # 展開済みパッケージストア（ハードリンク元）
│   └── x/                          # n1x 用の一時隔離環境キャッシュ
└── tmp/                            # 同一 FS 上のアトミック展開用一時領域
```

### 環境変数

| 環境変数 | デフォルト | 用途 |
| :--- | :--- | :--- |
| `N1_HOME` | `~/.n1`（Windows: `%USERPROFILE%\.n1`） | バイナリ・グローバルデータ・キャッシュのルートディレクトリ |
| `N1_NODE_MIRROR` | `https://nodejs.org/dist` | Node.js 配布元ミラー URL |
| `N1_REGISTRY` | `https://registry.npmjs.org` | npm レジストリ URL |
| `N1_RELEASE_BASE_URL` | `https://github.com/tako-dayo8/n1/releases` | `n1 upgrade` の配布元ベース URL（ミラー切替・テスト用） |
| `N1_LIBC` | 自動検出（Linux のみ） | `optionalDependencies` のフィルタに使用する Linux libc を上書き（`glibc` または `musl`）。非 Linux 環境では無視 |
| `HTTP_PROXY` / `HTTPS_PROXY` / `NO_PROXY` | Go 標準 (`http.ProxyFromEnvironment`) | プロキシ設定 |

インストーラ専用の環境変数（`N1_VERSION`、`N1_NO_MODIFY_PATH`）については「[インストーラのオプション](#インストーラのオプション)」を参照してください。

---

## 現在の制限事項とロードマップ

コア体験をシンプルかつ堅牢に保つため、以下は現時点では対象外としています（多くは今後のリリースで対応予定）：

- **Strict (`pnpm` 型) `node_modules` レイアウト**: 現在は `HoistedLinker`（フラット配置＋衝突時ネスト）を採用。`Linker` インターフェースで分離済みのため、今後のリリースで選択式対応予定。
- **Monorepo / Workspaces**: `package.json` の `workspaces` は未対応。
- **ライフサイクルスクリプト自動実行**: `preinstall` / `install` / `postinstall` / `prepare` および `n1 run` の `pre<script>` / `post<script>` フックは自動実行しません。
- **プライベートレジストリ認証**: `.npmrc` パースおよび認証トークンは未対応。
- **他ツールロックファイル互換**: `package-lock.json` / `pnpm-lock.yaml` / `yarn.lock` の読み書きは未対応。

---

## コントリビューション・セキュリティ

- **コントリビューション**: バグ報告、機能提案、ドキュメント改善、Pull Request を歓迎します（日本語・英語どちらでも可）。開発環境構築、ブランチ／PR フロー、コミット規約、AI 支援コントリビューションの方針は [CONTRIBUTING_JA.md](./CONTRIBUTING_JA.md)（[English](./CONTRIBUTING.md)）を参照してください。
- **行動規範**: 本プロジェクトへの参加にあたっては [行動規範 (CODE_OF_CONDUCT.md)](./CODE_OF_CONDUCT.md) に準拠してください。
- **セキュリティ**: 脆弱性は公開 Issue には記載せず、[SECURITY.md](./SECURITY.md) に従って GitHub Security Advisories から非公開でご報告ください。

---

## ライセンス

このプロジェクトは [Mozilla Public License 2.0](./LICENSE)（MPL-2.0）の下で公開されています。
