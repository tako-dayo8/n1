# n1 Phase 2 設計・要件仕様書 (SPEC_PHASE2.md)

- **対象フェーズ**: Phase 2（自己アップデート・グローバルパッケージ管理・Node.js アンインストール・旧 `n1 use` 完全廃止）
- **作業ブランチ**: `feat/phase2`（`main` から分岐し `fab3338` の CLI 整理を取り込み済み。全 Wave の隔離 worktree は `feat/phase2` を起点とし、完了後 `feat/phase2` へ統合して `main` 向け PR でマージする）
- **最終更新日**: 2026-12-10
- **ステータス**: 完了（`feat/phase2` 全 Wave 実装・1対1レビュー・独立テスト・統合ゲート・Docker 実環境 E2E 通過済み）
- **前提ドキュメント**: [SPEC.md](./SPEC.md)（Phase 1 MVP）、[CI_CD.md](./CI_CD.md)（GitHub Releases 配布契約）

---

## 1. Phase 2 スコープ概要

Phase 2 は実用上優先度の高い以下 3 機能＋非推奨コマンド整理に絞って実装する。

1. **自己アップデート**: `n1 upgrade [version] [--check]`
2. **グローバルパッケージ管理**: `n1 add -g <pkg...>` / `n1 remove -g <pkg...>` / `n1 list -g`（`uv tool` 型・パッケージ単位隔離）
3. **Node.js アンインストール**: `n1 node uninstall <version...> [--force]`（エイリアス: `rm`, `remove`）
4. **旧トップレベル `n1 use` の完全廃止**: 非推奨エイリアス `newUseCmd` を `rootCmd` から削除し、`n1 use` 実行時は未知コマンドとしてエラー終了（終了コード 1）させる（Node.js 切替は `n1 node use` に一本化）

---

## 2. 共通基盤拡張（`internal/config`）

### 2.1 新規環境変数・定数・フィールド

| 項目 | 値 / 型 | 用途 |
| :--- | :--- | :--- |
| `DefaultReleaseBaseURL` | `"https://github.com/tako-dayo8/n1/releases"` | `n1 upgrade` の配布元ベース URL（`scripts/install.{sh,ps1}` と統一） |
| `EnvReleaseBaseURL` | `"N1_RELEASE_BASE_URL"` | 配布元オーバーライド用環境変数（テスト・ミラー切替） |
| `Config.ReleaseBaseURL` | `string` | `resolveURL(os.Getenv(EnvReleaseBaseURL), DefaultReleaseBaseURL)` |

### 2.2 新規パスヘルパーメソッド（`*config.Config`）

```go
func (c *Config) GlobalDir() string          // <Home>/global
func (c *Config) GlobalPackagesDir() string  // <Home>/global/packages
func (c *Config) GlobalManifestFile() string // <Home>/global/packages.toml
```

- `EnsureDirs()` の作成対象に `c.GlobalDir()` および `c.GlobalPackagesDir()` を追加する（冪等）。

### 2.3 `~/.n1` 追加ディレクトリ構成

```text
~/.n1/
├── bin/
│   ├── n1                          # 予約保護名（本体バイナリ）
│   ├── n1x  -> n1                  # 予約保護名（透過シム）
│   ├── node -> n1                  # 予約保護名（透過シム）
│   └── <cmd>                       # グローバルパッケージの公開コマンド（Windows: <cmd>.cmd）
└── global/
    ├── packages.toml               # 導入済みグローバルパッケージのマニフェスト（TOML）
    └── packages/
        └── <encoded-pkg>/          # パッケージ単位の完全隔離ディレクトリ（例: typescript, @biomejs+biome）
            ├── n1.lock             # そのパッケージ単体の論理依存ロック
            └── node_modules/       # HoistedLinker による展開（.bin/ 含む）
```

---

## 3. 機能 1: 自己アップデート（`n1 upgrade`）

### 3.1 コマンド仕様

```text
n1 upgrade [version] [--check]
```

| 要素 | 仕様 |
| :--- | :--- |
| 引数 | 0 個（最新安定版へ更新）または 1 個（`latest` / `v0.2.0` / `0.2.0` 形式のバージョン指定）。2 個以上はエラー。 |
| `--check` | バージョン解決と比較のみ実行し、ダウンロードやバイナリ置換を行わない。 |
| 出力 (`stdout`) | ・最新済み: `n1 is already up to date (v<cur>)`<br>・`--check`（更新あり）: `Update available: v<cur> -> v<target>`<br>・`--check`（ダウングレード等の明示ターゲット）: `Target version: v<target> (current: v<cur>)`<br>・更新完了: `Upgraded n1 from v<cur> to v<target> (<exePath>)` |
| 進捗 (`stderr`) | ダウンロード・検証・置換のフェーズメッセージを `stderr` に出力する。 |

### 3.2 パッケージ設計（`internal/selfupdate`）

#### 公開型・関数

```go
package selfupdate

var (
    ErrInvalidVersion      = errors.New("invalid n1 version")
    ErrChecksumMismatch    = errors.New("SHA-256 checksum mismatch")
    ErrChecksumNotFound    = errors.New("checksum entry not found")
    ErrUnsupportedPlatform = errors.New("unsupported platform")
)

type Platform struct {
    GOOS   string
    GOARCH string
}

type Manager struct {
    Config         *config.Config
    Client         *http.Client // nil 時はタイムアウト付きデフォルトクライアント
    Platform       Platform     // ゼロ値時は runtime.GOOS / runtime.GOARCH
    ProgressWriter io.Writer    // 進捗ログ出力先（stderr）
}

type Options struct {
    CurrentVersion string // 現在の CLI バージョン（先頭 "v" の有無を吸収）
    TargetVersion  string // "" または "latest" で最新安定版、それ以外は指定バージョン
    ExecutablePath string // 置換対象の実行ファイルパス（空時は os.Executable()）
    CheckOnly      bool   // true の場合ダウンロード・置換を行わない
    SyncShims      bool   // true（既定）で置換後に cfg.BinDir() のシムを再同期
}

type Result struct {
    CurrentVersion string // "v" なし正規化済み（例: "0.1.0"）
    TargetVersion  string // "v" なし正規化済み（例: "0.2.0"）
    AlreadyLatest  bool
    CheckOnly      bool
    Upgraded       bool
    ExecutablePath string
    ShimsSynced    bool
}

func NewManager(cfg *config.Config) *Manager
func CurrentPlatform() Platform
func (m *Manager) Upgrade(ctx context.Context, opts Options) (*Result, error)
```

#### 詳細仕様・安全性要件

1. **バージョン解決（GitHub API レート制限回避）**:
   - `TargetVersion` が空または大文字小文字無視で `"latest"` の場合、`${ReleaseBaseURL}/latest` へ HTTP GET（またはリダイレクト追跡）を行い、最終 URL（または `Location` ヘッダ）の `.../tag/vX.Y.Z` からタグを抽出する（`scripts/install.sh` と同一契約）。
   - リダイレクトしない／`/tag/` を含まない URL の場合はエラーを返す。
   - 指定バージョンは先頭 `v` を除去し、正規表現 `^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$` で厳格検証する（パストラバーサル・不正文字防止）。
2. **現バージョン比較**:
   - `CurrentVersion` も先頭 `v` を正規化して比較する。
   - `normalize(CurrentVersion) == TargetVersion` の場合、`AlreadyLatest: true` を返してネットワーク取得（アーカイブ DL）を行わずに終了する。
   - `CheckOnly == true` の場合、解決・比較のみで即座に `Result{CheckOnly: true, ...}` を返す。
3. **プラットフォーム・アーカイブ名（[CI_CD.md §2](./CI_CD.md) 準拠）**:
   - サポート対象: `linux/amd64`, `linux/arm64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`, `windows/arm64`。その他は `ErrUnsupportedPlatform`。
   - Unix: `n1_<ver>_<os>_<arch>.tar.gz`（内包バイナリ: `n1`）
   - Windows: `n1_<ver>_windows_<arch>.zip`（内包バイナリ: `n1.exe`）
   - ダウンロード URL:
     - `${ReleaseBaseURL}/download/v<ver>/<archive>`
     - `${ReleaseBaseURL}/download/v<ver>/SHA256SUMS.txt`
4. **ダウンロード・SHA-256 検証・展開**:
   - 一時ディレクトリは `cfg.TmpDir()` 配下に作成し `defer os.RemoveAll` で必ず削除する。
   - `SHA256SUMS.txt` から `<64桁hex>  <archive>`（先頭 `*` 許容・`\r\n` 許容）を抽出し、ダウンロードしたアーカイブの SHA-256 と厳密照合する。不一致時は `ErrChecksumMismatch`、該当行なしは `ErrChecksumNotFound`。
   - `.tar.gz` / `.zip` 展開時は Zip Slip（`..` や絶対パス）を拒否し、ルート直下の `n1`（Windows は `n1.exe`）の通常ファイルのみ安全に取り出す。
5. **自己バイナリのアトミック置換**:
   - 置換対象パスは `filepath.Abs` + `filepath.EvalSymlinks` で実体バイナリを解決する（シムやシンボリックリンク経由で呼ばれた場合も実体 `n1` を置換）。
   - **Unix (`replace_unix.go`)**: 置換対象と同じディレクトリに一時ファイルを作成し、新バイナリを書き込んで `0o755` 付与後、`os.Rename(tmpPath, exePath)` でアトミック置換。
   - **Windows (`replace_windows.go`)**:
     1. 同一ディレクトリに残存する古いバックアップ（`.<base>.old-*`）を best-effort で掃除。
     2. 同一ディレクトリに新バイナリを一時ファイルとして書き出す。
     3. 実行中バイナリを `os.Rename(exePath, backupPath)` で退避 → `os.Rename(tmpPath, exePath)` で配置。
     4. 配置失敗時は `os.Rename(backupPath, exePath)` でロールバック。
     5. 成功後 `os.Remove(backupPath)` を best-effort 実行（実行中ロックで削除できなくてもエラーにしない）。
6. **シム再同期**:
   - `opts.SyncShims` が `true` の場合、置換後に `cfg.BinDir()` が存在し、かつ `exePath` が `cfg.BinDir()` 配下にある（または `cfg.BinDir()` に `node` / `n1x` シムが既に存在する）場合、`shim.InstallShims(cfg.BinDir(), exePath)` を呼び出して `node` / `n1x` シムを新バイナリへ同期する（特に Windows でハードリンク／コピー方式だった場合に旧バイナリが残るのを防ぐ）。

---

## 4. 機能 2: グローバルパッケージ管理（`n1 add -g` / `n1 remove -g` / `n1 list -g`）

### 4.1 格納方式（`uv tool` 型・パッケージ単位隔離）

各グローバルパッケージを `~/.n1/global/packages/<encoded-pkg>/` に完全隔離して配置し、そのパッケージ自身が `package.json` の `bin` フィールドで宣言するコマンドのみ `~/.n1/bin/` にリンク／ラッパーとして公開する。

- パッケージ間の依存衝突が発生しない。
- `remove -g` で孤立依存を残さずディレクトリ丸ごと安全削除できる。
- プロジェクト外（`package.json` が無いディレクトリ）からでも `add -g` / `remove -g` / `list -g` を実行できる。

### 4.2 マニフェスト仕様（`~/.n1/global/packages.toml`）

```toml
manifest_version = 1

[[packages]]
name = "@biomejs/biome"
spec = "^1.9.4"
version = "1.9.4"
bins = ["biome"]

[[packages]]
name = "typescript"
spec = "^5.7.2"
version = "5.7.2"
bins = ["tsc", "tsserver"]
```

- `[[packages]]` は `name` 昇順、各 `bins` は文字列昇順で必ずソート正規化し、同一 FS 上のアトミック write（一時ファイル → `os.Rename`）で書き込む。

### 4.3 予約名保護 & 衝突ルール

1. **予約名（上書き禁止）**: `n1`, `n1x`, `node`（大文字小文字無視、`.exe` / `.cmd` 拡張子除去後で判定）。
   - いずれかの bin 名が予約名と一致するパッケージは `ErrReservedBinName` で拒否する。
2. **他グローバルパッケージとの bin 名衝突**:
   - 別の導入済みグローバルパッケージがすでに所有している bin 名と衝突する場合は `ErrBinConflict`（衝突コマンド名と所有パッケージ名を明示）で拒否する。
   - **同一パッケージの再インストール／バージョン変更**（例: `n1 add -g typescript@5.8.0`）は許可し、古い bin エントリのうち新バージョンで消えたものを掃除し、新しい bin エントリへアトミックに差し替える。
3. **非管理ファイル保護**:
   - `~/.n1/bin/<cmd>` にマニフェスト管理外のファイルが既に存在する場合（ユーザーが手動配置した別ツール等）は、無断上書きを避けて `ErrBinConflict` で拒否する。
4. **露出対象 bin**:
   - 対象パッケージ自身の `package.json` の `bin` フィールド（`p.Bin`）のみ `~/.n1/bin/` へ露出する（間接依存の bin は露出しない）。
   - `bin` を持たないパッケージのインストールはエラーにせず許可し、`bins: []` として登録する（CLI で露出コマンドがない旨を表示または括弧なし表示）。
5. **bin エントリ生成方式**:
   - **Unix (`bin_unix.go`)**: `~/.n1/bin/<cmd>` に相対シンボリックリンク `../global/packages/<encoded-pkg>/node_modules/.bin/<cmd>` を作成（ターゲット存在確認＆実行権限確保済み）。
   - **Windows (`bin_windows.go`)**: `~/.n1/bin/<cmd>.cmd` に以下ラッパーを作成：
     ```bat
     @ECHO off
     call "%~dp0\..\global\packages\<encoded-pkg>\node_modules\.bin\<cmd>.cmd" %*
     ```
     （`%~dp0` 相対参照なので `N1_HOME` にスペースが含まれても安全に動作し、`node` は `PATH` 上の `~/.n1/bin/node.exe` シム経由で実行される）

### 4.4 パッケージ設計（`internal/globalpkg`）

```go
package globalpkg

const CurrentManifestVersion = 1

var (
    ErrPackageNotInstalled = errors.New("global package is not installed")
    ErrReservedBinName     = errors.New("binary name is reserved by n1")
    ErrBinConflict         = errors.New("binary name conflicts with an existing command")
)

type Manifest struct {
    ManifestVersion int              `toml:"manifest_version"`
    Packages        []InstalledEntry `toml:"packages"`
}

type InstalledEntry struct {
    Name    string   `toml:"name"`
    Spec    string   `toml:"spec"`
    Version string   `toml:"version"`
    Bins    []string `toml:"bins"`
}

type Manager struct {
    Config         *config.Config
    Registry       *registry.Client
    Store          *store.Store
    Linker         linker.Linker
    Concurrency    int
    ProgressWriter io.Writer
}

type AddResult struct {
    Installed []InstalledEntry // 今回追加・更新したパッケージ一覧（name 昇順）
    Downloaded int             // ストアへ新規ダウンロードしたパッケージ総数
}

type RemoveResult struct {
    Removed     []string // 削除したパッケージ名一覧
    RemovedBins []string // ~/.n1/bin から削除したコマンド名一覧（昇順）
}

func NewManager(cfg *config.Config) *Manager
func (m *Manager) Add(ctx context.Context, specs []string) (*AddResult, error)
func (m *Manager) Remove(ctx context.Context, names []string) (*RemoveResult, error)
func (m *Manager) List() ([]InstalledEntry, error)
```

#### トランザクション・安全性ルール
- **Add**:
  - 複数パッケージ指定（例: `n1 add -g typescript prettier`）は全件パース・重複統合（同一パッケージが複数回書かれた場合は後勝ち）する。
  - パッケージごとに `cfg.TmpDir()` 内のステージングディレクトリへ `Linker.Link` と `lockfile.Write` を完了させてから、予約名・bin 衝突を事前検証する。
  - 隔離ディレクトリ `~/.n1/global/packages/<encoded-pkg>` をステージングから安全置換（既存更新時は旧ディレクトリを一時退避 → 新ディレクトリ配置 → 旧ディレクトリ削除、失敗時はロールバック）。
  - `~/.n1/bin/` に新 bin エントリを作成し、再インストール時に不要になった旧 bin エントリを削除。
  - 最後に `packages.toml` をアトミック更新。
- **Remove**:
  - 複数パッケージ指定時は事前に全件が `packages.toml` に存在することを検証（1つでも未導入なら一切削除せず `ErrPackageNotInstalled`）。
  - 各パッケージが所有していた bin エントリを `~/.n1/bin/` から削除（予約名は絶対に消さない二重防御）。
  - `~/.n1/global/packages/<encoded-pkg>` を削除（`GlobalPackagesDir()` 直下であることを検証してから `os.RemoveAll`）。
  - `packages.toml` をアトミック更新。
- **List**:
  - `packages.toml` が存在しない場合は空スライスと `nil` エラーを返す（ネットワークアクセス不要）。

### 4.5 CLI 統合仕様

| コマンド | 動作 |
| :--- | :--- |
| `n1 add -g <pkg...>` (`--global`) | グローバル追加。`-D` / `--save-dev` との併用はエラー。出力例: `Installed globally: typescript@5.7.2 (bins: tsc, tsserver)` |
| `n1 remove -g <pkg...>` (`rm -g`, `--global`) | グローバル削除。出力例: `Removed globally: typescript (bins removed: tsc, tsserver)` |
| `n1 list -g` (`ls -g`, `--global`) | グローバル導入済みパッケージ一覧を表示（プロジェクト外でも実行可能）。`-g` なし時は既存のプロジェクト直接依存パッケージ一覧（`Dependencies:` / `DevDependencies:`）を表示。 |

`n1 list -g` 出力フォーマット:
```text
Global packages:
  @biomejs/biome@1.9.4   (bins: biome)
  typescript@5.7.2       (bins: tsc, tsserver)
```
0 件時:
```text
Global packages:
  (none)
```

---

## 5. 機能 3: Node.js アンインストール（`n1 node uninstall`）

### 5.1 コマンド仕様

```text
n1 node uninstall <version...> [-f|--force]
```

- **エイリアス**: `rm`, `remove`（`n1 node rm 20`, `n1 node remove 22.11.0`）
- **引数**: 1 個以上のバージョン指定（`n1 node install` と対称。重複指定は解決後に重複除外）。`cobra.ArbitraryArgs` を用い、引数 0 個時は `missing Node.js version (usage: n1 node uninstall <version...>, e.g. "n1 node uninstall 22")` のように `n1 node use` / `n1 node install` と統一した usage 付きエラーを返す。
- **フラグ**: `-f`, `--force`（アクティブ／グローバルデフォルト保護を解除して削除）
- **ネットワークアクセス**: 不要（ローカルの `~/.n1/toolchains/` に対してオフライン完結で動作する）。

### 5.2 パッケージ設計（`internal/toolchain/uninstall.go`）

```go
package toolchain

var (
    ErrVersionNotInstalled    = errors.New("Node.js version is not installed")
    ErrAmbiguousVersion       = errors.New("version matches multiple installed Node.js versions")
    ErrVersionProtected       = errors.New("cannot uninstall active or global default Node.js version")
)

type UninstallOptions struct {
    WorkDir string // アクティブバージョン検出の起点ディレクトリ（空時は os.Getwd()）
    Force   bool   // true 時のみアクティブ／デフォルトバージョンの削除を許可
}

type UninstallResult struct {
    Removed       []InstalledVersion // 削除完了したバージョン一覧（指定解決順・重複なし）
    RemovedDefault bool              // グローバルデフォルト設定と一致するバージョンを削除した場合 true
    DefaultVersion string            // RemovedDefault == true 時の該当バージョン
}

func (m *Manager) Uninstall(specs []string, opts UninstallOptions) (*UninstallResult, error)
```

### 5.3 バージョン解決・保護・削除ルール

1. **ローカル解決（オフライン）**:
   - `m.ListInstalled()` から対象を解決する。
   - 完全指定（`22.11.0` / `v22.11.0`）: 一致する導入済みがあればそれを選択、なければ `ErrVersionNotInstalled`。
   - 部分指定（`22` / `v22` / `22.11` / `v22.11`）: プレフィックス一致（`<major>.` または `<major>.<minor>.`）する導入済みを検索。
     - 0 件 → `ErrVersionNotInstalled`
     - 1 件 → そのバージョンを選択
     - 2 件以上 → `ErrAmbiguousVersion`（一致した導入済みバージョン一覧をエラーメッセージに列挙して明示指定を促す）
   - 空文字や不正形式はエラー。
2. **アクティブ & グローバルデフォルト保護（事前全件バリデーション）**:
   - 削除処理に入る**前**に、全 `specs` を解決・重複統合し、保護チェックを完了させる（1 件でも失敗すれば 1 つも削除しない）。
   - 保護対象セットの特定:
     - **グローバルデフォルト**: `m.Config.DefaultVersionFile()` を読み、完全バージョンまたはキャッシュ済み index で解決できるバージョン（ローカル導入済みと一致するもの）を保護対象（理由: `global default`）とする。
     - **カレントアクティブ**: キャッシュ済み `node-index.json`（あれば）を用いた `m.resolveActiveOffline(workDir, cachedReleases)` で解決できたバージョン（`SourceLatestLTS` は未設定フォールバックなので除外し、`.node-version` / `.nvmrc` / `package.json (engines.node)` / `default` に由来するものを保護対象とする）。
   - `opts.Force == false` で保護対象に該当した場合、`ErrVersionProtected` をラップした分かりやすいエラーを返す（例: `cannot uninstall Node.js v22.11.0 (active via .node-version); re-run with --force to remove anyway`）。
   - `opts.Force == true` で削除した場合、もし削除対象にグローバルデフォルトバージョンが含まれていれば `res.RemovedDefault = true`・`res.DefaultVersion = ver` を設定する（CLI が `stderr` へ `Warning: removed global default Node.js v<ver>; run "n1 node use -g <version>" to set a new default` を出力。`default-version` ファイル自体は勝手に消さない）。
3. **安全なディレクトリ削除**:
   - 削除対象ディレクトリが `filepath.Clean(m.Config.ToolchainsDir())` の直接の子ディレクトリであることを必ず検証してから `os.RemoveAll(dir)` を実行する。
4. **CLI 出力**:
   - 各削除バージョンごとに `stdout` へ `Uninstalled Node.js v<ver>` を出力する。
   - `RemovedDefault == true` の場合は `stderr` へ警告を出力する。

---

## 6. 実装ウェーブ & マルチエージェント分割計画

[coding-workflow.md](./coding-workflow.md) に基づき、ファイル境界が衝突しない構成で並列実装する。

### Wave 0（基盤・先行反映）
- `internal/config/config.go`（`ReleaseBaseURL`, `GlobalDir`, `GlobalPackagesDir`, `GlobalManifestFile`, `EnsureDirs` 拡張）
  - 小規模な共通インターフェース前提のため、マネージャー（または先行コーダー）が確定・反映してから Wave 1 を並列起動する。

### Wave 1（3 機能コア並列実装・各隔離 worktree + 1対1 レビュー）
| 担当 | 対象ファイル（排他境界） | 実装内容 |
| :--- | :--- | :--- |
| **Coder A (`selfupdate`)** | `internal/selfupdate/{selfupdate,archive,replace_unix,replace_windows}.go` | GitHub Releases `/latest` 解決・DL・SHA-256 検証・安全展開・OS 別自己置換・シム再同期 |
| **Coder B (`globalpkg`)** | `internal/globalpkg/{manifest,manager,bin_unix,bin_windows}.go` | `packages.toml` 読み書き・隔離展開・予約名/衝突検知・OS 別 bin リンク生成・`Add`/`Remove`/`List` |
| **Coder C (`toolchain`)** | `internal/toolchain/uninstall.go` | オフラインローカル解決・曖昧指定拒否・アクティブ/デフォルト保護・`--force`・安全削除 |

### Wave 2（CLI 統合 + レビュー）
| 担当 | 対象ファイル | 実装内容 |
| :--- | :--- | :--- |
| **Coder D (`cli`)** | `internal/cli/{root,use,upgrade,add,remove,list,node}.go` | `n1 upgrade`, `n1 add -g`, `n1 remove -g`, `n1 list -g`, `n1 node uninstall` のコマンド配線・フラグ検証・出力整形、および旧トップレベル `n1 use`（`newUseCmd`・`deprecatedUseWarning`）の完全削除 |

### Wave 3（独立テスト徹底型・機能毎並列テスト）
| 担当 | 対象ファイル | 検証観点 |
| :--- | :--- | :--- |
| **Tester A (`selfupdate`)** | `internal/selfupdate/selfupdate_test.go` | モック HTTP サーバーでの `/latest` リダイレクト解決・バージョン指定・`--check`・最新済みスキップ・SHA-256 改ざん拒否・Zip Slip 拒否・バイナリ置換＆シム同期 |
| **Tester B (`globalpkg`)** | `internal/globalpkg/globalpkg_test.go` | モック npm レジストリでの単体/複数/スコープ付き追加・再インストール時の旧 bin 掃除・予約名 (`node`/`n1`/`n1x`) 拒否・他パッケージとの bin 衝突拒否・非管理ファイル保護・削除＆一覧・プロジェクト外実行 |
| **Tester C (`toolchain`)** | `internal/toolchain/uninstall_test.go` | 完全/部分指定解決・複数一致時の曖昧エラー・未導入エラー・`.node-version`/`.nvmrc`/`engines.node`/`default-version` 保護・`--force` 強制削除＆デフォルト警告・複数指定時の事前バリデーション（部分削除しない） |
| **Tester D (`cli`)** | `internal/cli/phase2_cli_test.go`（＋既存 `cli_test.go` の `n1 use` 廃止追従） | `n1 upgrade`（**実バイナリ自己置換統合テスト**: `-ldflags` で `0.1.0` / `0.2.0` をビルドし実行中プロセス自身の置換・シム同期・2回目 `already up to date`・Windows `.old` 掃除まで検証）、`n1 add -g`, `n1 remove -g`, `n1 list -g`, `n1 node uninstall` の E2E CLI テスト、排他フラグエラー（`-g -D`）、旧 `n1 use` がエラー終了することの検証 |

### Wave 4（統合ゲート & ドキュメント同期）
- `go vet ./...`
- `go test -count=1 -cover ./...`
- 6 ターゲットクロスコンパイル（`linux/darwin/windows` × `amd64/arm64`）
- `docker build -t n1-test .` で `n1-test` イメージを最新状態へ再ビルド（[RULE.md §4](../RULE.md) 準拠）＋ Docker 実環境疎通確認（`n1 add -g typescript` → `tsc --version`、`n1 list -g`、`n1 remove -g typescript`、`n1 node uninstall`、`n1 upgrade` 実 GitHub Releases `v0.1.0` 疎通、旧 `n1 use` エラー確認）
- `README.md` / `README_JA.md` / `.agent/docs/SPEC.md` / `.agent/TASKS.md` / `.agent/MEMORY.md` 同期
