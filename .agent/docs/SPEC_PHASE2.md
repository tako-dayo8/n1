# n1 Phase 2 設計・要件仕様書 (SPEC_PHASE2.md)

- **対象フェーズ**: Phase 2（自己アップデート・グローバルパッケージ管理・Node.js アンインストール・旧 `n1 use` 完全廃止・**`optionalDependencies`（`os`/`cpu`/`libc` フィルタ）対応**）
- **作業ブランチ**: `feat/phase2`（`main` から分岐し `fab3338` の CLI 整理を取り込み済み。全 Wave の隔離 worktree は `feat/phase2` を起点とし、完了後 `feat/phase2` へ統合して `main` 向け PR でマージする）
- **最終更新日**: 2026-12-14
- **ステータス**: 機能 1〜3＋`n1 use` 廃止は実装・統合ゲート通過済み（`v0.3.0-beta.1` 公開済み）。**機能 4（`optionalDependencies`, §6）およびマージ前実レジストリ E2E（`.github/workflows/e2e.yml`）の設計確定 — Wave 5 実装中**
- **前提ドキュメント**: [SPEC.md](./SPEC.md)（Phase 1 MVP）、[CI_CD.md](./CI_CD.md)（GitHub Releases 配布契約）

---

## 1. Phase 2 スコープ概要

Phase 2 は実用上優先度の高い以下 4 機能＋非推奨コマンド整理に絞って実装する（4 は `v0.3.0-beta.1` の実機検証で `tsx` / `esbuild` が動かないことが判明したため追加）。

1. **自己アップデート**: `n1 upgrade [version] [--check]`
2. **グローバルパッケージ管理**: `n1 add -g <pkg...>` / `n1 remove -g <pkg...>` / `n1 list -g`（`uv tool` 型・パッケージ単位隔離）
3. **Node.js アンインストール**: `n1 node uninstall <version...> [--force]`（エイリアス: `rm`, `remove`）
4. **旧トップレベル `n1 use` の完全廃止**: 非推奨エイリアス `newUseCmd` を `rootCmd` から削除し、`n1 use` 実行時は未知コマンドとしてエラー終了（終了コード 1）させる（Node.js 切替は `n1 node use` に一本化）
5. **`optionalDependencies`（`os`/`cpu`/`libc` フィルタ）対応**（詳細は §6）: `esbuild` / `tsx` / `vite` / `rollup` / `@biomejs/biome` / `lightningcss` / `@swc/core` などネイティブバイナリを OS・CPU 別の optional パッケージとして配布するツールを動作させる。`n1.lock` を `lockfile_version = 2` へ更新し、`n1 install` / `n1 add` / `n1x` / `n1 add -g` の全経路で自ホスト向けバイナリのみ取得・配置する。`peerDependencies` は引き続きスコープ外。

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

## 6. 機能 4: `optionalDependencies`（`os`/`cpu`/`libc` フィルタ）対応

> **ステータス: 設計確定（2026-12-14）**。D1〜D6 およびマージ前実レジストリ E2E（`.github/workflows/e2e.yml`）方針すべて確定済み。Wave 5（§7）で実装する。

### 6.1 背景・目的

- 実機検証（`v0.3.0-beta.1`）で **`tsx` が動かない**ことが判明した。原因は `tsx` → `esbuild` が、OS/CPU 別ネイティブバイナリ（`@esbuild/linux-x64` 等）を **`optionalDependencies`** で配布しているのに対し、現行の resolver が `optionalDependencies` を一切解決しない（[SPEC.md §5](./SPEC.md) で MVP スコープ外としていた）ため、肝心のバイナリが `node_modules` に入らないこと。
- 同方式の `vite` / `rollup` / `@biomejs/biome` / `lightningcss` / `@swc/core` / `tailwindcss` v4 / `fsevents`（macOS のみ）も同様に影響を受けている。
- **目的**: `optionalDependencies` を npm 互換のセマンティクスで解決し、自ホスト（OS・CPU・libc）に合致するものだけを取得・配置する。`n1 install` / `n1 add` / `n1x` / `n1 add -g` のすべての経路で動作させる。

### 6.2 スコープ

| 区分 | 内容 |
| :--- | :--- |
| **対象** | ① 依存パッケージ（推移依存含む）の `optionalDependencies` 解決 ② ルート `package.json` の `optionalDependencies` ③ `os` / `cpu` / `libc` によるホスト適合判定（npm 互換の否定 `!` 含む） ④ `n1.lock` スキーマ拡張（`lockfile_version = 2`） ⑤ `n1x` / `n1 add -g` / `n1 install` / `n1 add` / `n1 remove` の全経路への適用 ⑥ ルート `package.json` の `optionalDependencies` の読み書き（ラウンドトリップ保持） |
| **対象外（明示）** | `peerDependencies` 自動解決 / ライフサイクルスクリプト（`esbuild` の `postinstall` 最適化はスキップされるが、`esbuild` は JS フォールバックで動作する）/ `n1 add -O`（`--save-optional`）/ クロスターゲット指定（`--os` `--cpu` `--libc`）/ `--no-optional` / Strict レイアウト |

### 6.3 設計判断（確定：D1〜D6 すべて推奨案を採用）

| # | 論点 | 推奨案 | 代替案 |
| :--- | :--- | :--- | :--- |
| **D1** | `n1.lock` に何を記録するか | **全プラットフォーム分の optional パッケージを `os`/`cpu`/`libc` 付きで記録し、取得・配置時にホストでフィルタ**（npm と同方式）。ロックが OS・CPU・libc に依存せず、macOS で生成した `n1.lock` を Linux/Windows/CI でそのまま `--frozen-lockfile` 利用できる | ホスト適合分のみ記録（ロックが生成環境依存になり、チーム/CI で壊れる） |
| **D2** | ロックのスキーマ版 | **`lockfile_version` を `1` → `2` へ更新**。v1 ロックは optional 情報を持たず「`optional` が無い」のか「古い」のか判別不能なため、v1 は陳腐化扱いとし、通常は自動再解決で v2 へ移行、`--frozen-lockfile` はエラー（案内付き）。既存ユーザーの `tsx` 等も再 `n1 install` で自然に直る | v1 のまま項目追加（古いロックが「有効」と見なされ不具合が残る） |
| **D3** | **必須**依存（optional でない）が `os`/`cpu`/`libc` 不一致のとき | npm 同様 **エラー**（`EBADPLATFORM` 相当）。サイレントにスキップしない | 警告のみで続行 |
| **D4** | optional 子パッケージのメタデータ取得方法 | **完全一致バージョン（例 `"0.28.2"`）の optional エッジは、パッケージ全体の packument ではなく `GET /<name>/<version>`（バージョン単位 manifest）を取得**。実測: `esbuild` の optional 26 件は packument だと合計約 2.7 MB（`@esbuild/linux-x64` 単体 105 KB × 26）、バージョン単位なら 1 件約 2 KB（合計約 50 KB）。**加えて `libc` はバージョン単位 manifest にしか含まれない**（§6.4 実測） | 常に packument（低速・`libc` 欠落） |
| **D5** | `libc` の判定 | Linux のみ判定。ホストの libc は **`/bin/sh` の ELF インタプリタ（`PT_INTERP`）に `ld-musl` が含まれれば `musl`、それ以外は `glibc`**（標準ライブラリ `debug/elf` のみ・CGO 不要）。判定不能時は `glibc`。**環境変数 `N1_LIBC=glibc\|musl` で上書き可能**（公式 Node.js ビルドは glibc 専用のため、Alpine＋互換レイヤ等の例外用） | 常に `glibc` 固定（musl で誤選択） |
| **D6** | ルート `package.json` のラウンドトリップ | **`optionalDependencies` を保持**（現状は `n1 add`/`remove` の書き戻しで **未知フィールドが消える**既存問題があり、ユーザーの `optionalDependencies` / `peerDependencies` / `main` / `files` 等が失われる）。推奨: **未知のトップレベルキーを全保持**（`PackageJSON.Extra map[string]json.RawMessage`）。最小案: `OptionalDependencies` フィールドのみ追加 | 最小案のみ（他フィールド消失は別課題として残る） |

### 6.4 実測した npm レジストリの事実（設計根拠）

2026-12-11 に実レジストリで検証済み:

| 項目 | 結果 |
| :--- | :--- |
| packument（`Accept: application/vnd.npm.install-v1+json`）の各バージョン | `optionalDependencies` / `os` / `cpu` を**含む**。**`libc` は含まない**（`@rollup/rollup-linux-x64-musl` の packument は `libc` なし） |
| バージョン単位 manifest（`GET {registry}/{name}/{version}`、スコープは `@scope%2fname`） | `os` / `cpu` / **`libc`**（`["musl"]` / `["glibc"]`）を含み、サイズは約 2 KB。`dist`（tarball / integrity）・`bin`・`dependencies`・`optionalDependencies` も含む |
| `esbuild@latest` | `optionalDependencies` 26 件（`@esbuild/aix-ppc64` … 完全一致バージョン固定）、packument 約 889 KB |
| `@esbuild/linux-x64@latest` | `os: ["linux"]`, `cpu: ["x64"]`、packument 約 105 KB |
| `n1` の `store` 展開 | tar ヘッダの実行ビットを保持（`mode & 0o777 \| 0o600`）し、ハードリンクで配置するため、`bin/esbuild` 等のネイティブバイナリの実行権限は維持される（回帰テスト必須） |

### 6.5 `internal/platform`（新設・ホスト判定と適合判定）

```go
package platform

// Platform は Node.js (process.platform / process.arch) 表記のホスト識別子。
type Platform struct {
    OS   string // "linux" | "darwin" | "win32" | ...
    CPU  string // "x64" | "arm64" | "ia32" | "arm" | ...
    Libc string // "glibc" | "musl"（OS が linux のときのみ。それ以外は ""）
}

func Current() Platform                                   // GOOS/GOARCH + libc 検出 + N1_LIBC 上書き
func (p Platform) Matches(os, cpu, libc []string) bool    // 3 条件すべて満たす場合 true
func (p Platform) String() string                         // 例: "linux-x64 (glibc)", "darwin-arm64", "win32-x64"
```

- **GOOS → `OS`**: `linux→linux`, `darwin→darwin`, `windows→win32`（その他 `freebsd`/`openbsd`/`netbsd`/`aix`/`android` は同名、`solaris→sunos`）。
- **GOARCH → `CPU`**: `amd64→x64`, `arm64→arm64`, `386→ia32`, `arm→arm`, `ppc64le→ppc64`, `s390x→s390x`, `riscv64→riscv64`, `loong64→loong64`, `mips64le→mips64el`（配布 6 ターゲットは `x64` / `arm64` × `linux` / `darwin` / `win32`）。
- **適合判定（npm `npm-install-checks` 互換）**: リストが空なら適合。要素が `"any"` 1 件のみなら適合。`!x` は否定（ホスト値と一致したら不適合）。否定のみのリストは「否定に当たらなければ適合」、肯定要素を含むリストは「いずれかに一致すれば適合」。`libc` は **`p.OS == "linux"` かつ `p.Libc != ""` のときのみ**評価し、それ以外のホストでは無視する。
- **libc 検出** (`libc_linux.go`, `//go:build linux`): `N1_LIBC` が `glibc`/`musl` なら採用（不正値はエラー）。次に `/bin/sh` を `debug/elf` で開き `PT_INTERP` に `ld-musl` を含めば `musl`、読めない/ELF でない場合は `/lib/ld-musl-*.so.1` の存在で `musl`、いずれにも当たらなければ `glibc`。非 Linux は `""`（`libc_other.go`）。結果はプロセス内でキャッシュ（`sync.Once`）。

### 6.6 `internal/registry`

- `VersionMeta` を拡張: `OptionalDependencies map[string]string`、`OS`, `CPU`, `Libc []string`。`os`/`cpu`/`libc` は npm が文字列または配列を許容するため両形式をパースし、配列へ正規化（空文字・`null` は空）。`optionalDependencies` は既存 `dependencies` と同じ寛容パーサ（空配列 `[]` 許容）を再利用。
- 新規 `func (c *Client) FetchVersionMeta(ctx, name, version string) (*VersionMeta, error)`:
  - `GET {registry}/{encoded-name}/{version}`（`Accept: application/vnd.npm.install-v1+json`。実測でこの Accept でも `libc` を含む応答が返る）。404 は `ErrPackageNotFound`（バージョン不在も 404 のためこれで表現）。
  - **キャッシュ**: `~/.n1/cache/metadata/versions/<encoded-pkg>@<version>.json`。バージョン manifest は不変のため ETag 再検証なしで恒久利用し、破損時は再取得。書き込みは既存同様にアトミック。
- `registry.Client` の既存 `FetchPackageMeta` / ETag キャッシュは変更しない。

### 6.7 `internal/resolver`

- **エッジ種別**: `dependencies`（required）と `optionalDependencies`（optional）。**同名が両方に現れる場合は optional を優先**（npm 同様、範囲は optional 側を採用し optional エッジとして扱う）。
- **インターフェース**: 既存 `MetaFetcher` は不変。追加で `VersionMetaFetcher { FetchVersionMeta(ctx, name, version string) (*registry.VersionMeta, error) }` を定義し、**`MetaFetcher` 実装が同時にこれを満たす場合のみ** D4 の fast path を使用（満たさなければ packument 経由にフォールバック）。`pkgmgr.prefetchedMetaFetcher` / `runner.prefetchedMetaFetcher` 等のラッパーは `FetchVersionMeta` を**ベースへ委譲**すること（忘れると fast path が無効化される。単体テストで検証）。
- **解決順**: optional エッジも通常エッジと同じ BFS ウェーブで解決（並列度・singleflight キャッシュ共有）。
  - 範囲が**完全一致バージョン**（`semver` として厳密にパース可能で演算子・タグ・`*` を含まない）の optional エッジは `FetchVersionMeta` を使用。それ以外は packument + `MatchVersion`。
  - **`libc` 補完**: optional ノードで `os` が linux を許容し得る（`os` が空、または `linux` に適合）にもかかわらず `libc` 未取得（packument 経由）の場合、解決後の完全一致バージョンで `FetchVersionMeta` を 1 回呼び `libc` を補完する（ホストに依存せず常に補完し、**生成される `n1.lock` をホスト非依存にする**）。required ノードは補完しない（`libc` 制約は想定しない）。
- **optional エッジの失敗ポリシー**:
  - **スキップ（警告のみ）**: `registry.ErrPackageNotFound`（パッケージ/バージョン不在）、`ErrVersionNotFound`（範囲に合致するバージョンなし）。`Result.Warnings` に `skipped optional dependency <name>@<range> required by <parent>: <理由>` を追加し、ロックには記録しない。
  - **致命的**: 上記以外（ネットワーク断・5xx・JSON 破損・integrity 不整合など）は required と同様にエラーで中断（ロックが不完全になるのを防ぐ）。
- **`optional` フラグ**: 全 BFS 完了後に確定。**ルートの required 依存（`dependencies` + `devDependencies`）から required エッジのみを辿って到達できるノード以外は `Optional = true`**（optional エッジ経由でしか到達できない推移依存も optional）。決定的な後処理で算出する。
- **`Result` 拡張**: `Warnings []string`。`lockfile.Package` に §6.8 のフィールドを設定（`OS`/`CPU`/`Libc` はソート・重複排除）。
- **`Resolve` はホスト情報を受け取らない**（ロックのホスト非依存性 = D1 を型レベルで保証）。ホスト適合判定は §6.9 のインストール段階でのみ行う。
- ルート optional（`package.json` の `optionalDependencies`）は `Resolve` の入力を `rootDeps` 単一マップから **`RootDeps{Required, Optional map[string]string}`** へ拡張して渡す（既存呼び出しは `Required` のみ設定すれば従来どおり）。ルート optional も上記の失敗ポリシーを適用。

### 6.8 `internal/lockfile`（`lockfile_version = 2`）

```toml
lockfile_version = 2

[root]
name = "my-app"

[root.dependencies]
tsx = "^4.19.0"

[root.optional_dependencies]        # ルート package.json の optionalDependencies（無ければ省略）
fsevents = "^2.3.3"

[root.resolved]                     # required / dev / optional のうち解決できたもの
tsx = "4.19.2"

[[packages]]
name = "esbuild"
version = "0.28.2"
resolved = "https://registry.npmjs.org/esbuild/-/esbuild-0.28.2.tgz"
integrity = "sha512-..."

[packages.bin]
esbuild = "bin/esbuild"

[packages.optional_dependencies]    # 解決済みの optional エッジ（厳密バージョン）。全プラットフォーム分
"@esbuild/aix-ppc64" = "0.28.2"
"@esbuild/linux-x64" = "0.28.2"
# ...

[[packages]]
name = "@esbuild/linux-x64"
version = "0.28.2"
resolved = "https://registry.npmjs.org/@esbuild/linux-x64/-/linux-x64-0.28.2.tgz"
integrity = "sha512-..."
optional = true                     # optional エッジ経由でしか到達できない
os = ["linux"]
cpu = ["x64"]
# libc = ["glibc"]                  # 判明している場合のみ
```

- 追加フィールド: `Root.OptionalDependencies`（`optional_dependencies`）、`Package.Optional` / `OS` / `CPU` / `Libc` / `OptionalDependencies`。`Normalize()` で空は省略、`OS`/`CPU`/`Libc` は昇順ソート・重複排除、`[[packages]]` ソート規則は不変。
- **互換性・移行（D2）**: `CurrentVersion = 2`。`Unmarshal` は `lockfile_version != 2` を `ErrUnsupportedVersion` とする既存挙動を維持し、**v1 を陳腐化扱い**にする。
  - `n1 install` / `n1 add` / `n1 remove`（非 frozen）: ロック読み込み失敗 → 自動再解決 → v2 で書き戻し。`lockfile_version` が 1 のときのみ `stderr` に `n1.lock was created by an older n1 (lockfile_version 1); regenerating it with optionalDependencies support` を 1 回出力。
  - `n1 install --frozen-lockfile`: 既存どおり `ErrFrozenLockfile` で失敗し、メッセージに「`n1 install`（`--frozen-lockfile` なし）で再生成してください」を追記。
- `MatchesManifest`: `Root.OptionalDependencies` と `pkg.OptionalDependencies` の厳密一致を追加。ルート optional は**解決スキップされ得る**ため `Root.Resolved` への存在は必須としない（存在する場合は `PackageMap` に実在すること）。`Root.Resolved` の余剰名検査の許容名に optional 名を含める。

### 6.9 インストール段階のホスト適合フィルタ（`internal/pkgmgr`、`runner`、`globalpkg` で共通化）

- ロックの全ノードから **「インストール対象グラフ」** を作る共通関数を `pkgmgr` に集約し、`pkgmgr.Install/Add/Remove`・`runner.ensureXEnv`・`globalpkg.Add` がすべてこれを使う（現状 3 箇所で個別にグラフを組み立てているため、取りこぼし防止のため単一実装にする）:

  ```go
  // BuildLinkerGraph はロック/解決結果から linker.Graph を構築する。
  // host に適合しない optional ノードと、それらのみから到達可能な子孫は除外する。
  func BuildLinkerGraph(rootResolved map[string]string, pkgs []lockfile.Package,
      st *store.Store, host platform.Platform) (linker.Graph, GraphReport, error)

  type GraphReport struct {
      SkippedOptional int // ホスト不適合で除外した optional ノード数
  }
  ```
- アルゴリズム: ルート解決済み依存（required + optional）から BFS。各ノードで `host.Matches(os, cpu, libc)` を判定し、
  - **適合**: グラフへ追加し、`dependencies` と `optional_dependencies` の子を辿る。親の `Dependencies` マップには**適合した子のみ**を載せる。
  - **不適合 かつ `Optional`**: 除外（子孫は辿らない。他経路から適合到達する子孫は残る）。
  - **不適合 かつ非 `Optional`（required 経路で到達）**: **エラー**（D3）: `package <name>@<version> does not support this platform: requires os=[...] cpu=[...] libc=[...], host is linux-x64 (glibc)`。
- **ダウンロードもインストール対象のみ**: `downloadMissing` へ渡すのは `BuildLinkerGraph` が残したノードだけ（他 OS のバイナリは取得しない）。
- `Manager`（pkgmgr / globalpkg / runner が持つ設定）に `Platform platform.Platform` を追加（ゼロ値は `platform.Current()`）。**テスト用の注入点**（モック・クロス検証で使用）。
- **進捗表示**: 既存の `Linking N package(s)...` を、除外が 1 件以上のとき `Linking N package(s) (M platform-specific optional package(s) skipped for linux-x64 (glibc))...` に拡張。ホスト不適合のスキップ自体は警告にしない（`esbuild` で毎回 25 件出るため）。
- **`n1x` キャッシュ**: 旧版で作られた環境（ネイティブバイナリ無し）が残ると修復されないため、準備完了マーカーを `.n1x-ready` → **`.n1x-ready.v2`** に変更。v2 マーカーが無い既存環境ディレクトリは破棄して再構築する。
- **グローバルパッケージ**: `packages.toml`（`manifest_version = 1`）は変更しない。旧版で導入済みのパッケージ（例: `tsx`）は `n1 add -g <pkg>` の再実行（既存の同一パッケージ再インストール）で修復される旨をリリースノートに記載。隔離ディレクトリ内の `n1.lock` は v2 で書き出す。

### 6.10 `internal/project` と CLI

- `PackageJSON` に `OptionalDependencies map[string]string \`json:"optionalDependencies,omitempty"\`` を追加し読み書きする（D6）。推奨案では未知トップレベルキーを `Extra` に保持して書き戻す（キー順は構造体定義フィールド → 以降は辞書順。既存の出力形式を維持）。
- `n1 add <pkg>`: 追加先 `dependencies` / `devDependencies` への書き込み時、同名が `optionalDependencies` に存在すれば削除（既存の dependencies↔devDependencies 排他処理を 3 者に拡張）。`-O` フラグは本フェーズ対象外。
- `n1 remove <pkg>`: `optionalDependencies` 上の名前も削除対象にする（`ErrPackageNotInManifest` 判定を 3 マップに拡張）。
- `n1 list`: ルート `optionalDependencies` があれば `OptionalDependencies:` セクションを `DevDependencies:` の後に同形式で表示（解決済みバージョン併記。ホスト不適合等で未解決のときは `(not installed)`）。
- 既存の `n1 install --frozen-lockfile` / `n1 add -g` / `n1x` のコマンド仕様・フラグは変更なし。

### 6.11 セキュリティ・エッジケース

- optional パッケージも他と同一の検証（`dist.integrity` SRI、Zip Slip 防御、アトミック展開）を適用し、**optional だから検証を緩めない**。integrity 不一致は致命的エラー。
- 取得対象になった optional パッケージのダウンロード失敗（ネットワーク）は致命的エラー（サイレントに欠落させない）。
- `os`/`cpu`/`libc` が空のパッケージは全ホスト適合。`libc` 指定があるが非 Linux ホスト（macOS/Windows）では `libc` を無視（npm 同様）。
- optional ノードの `bin` はインストール対象に含まれた場合のみ `.bin` に反映（通常は `esbuild` 等のラッパーが `bin` を持つ）。
- 同一パッケージが required 経路と optional 経路の双方から到達する場合は **required 扱い**（`Optional = false`）。
- 解決順序・並列度に依存せずロックが決定的であること（`[[packages]]` / 各マップ / `os`・`cpu`・`libc` 配列のソート）。**同一入力から、ホスト OS・CPU・libc が異なる環境で `n1.lock` が完全に一致する**ことを不変条件とする。

### 6.12 テスト・完了条件（DoD）

- **`platform`（単体）**: GOOS/GOARCH マッピング、`Matches`（空・`any`・肯定・否定・否定のみ・肯定否定混在・大文字小文字は区別）、`libc` の linux 限定評価、`N1_LIBC` 上書き（有効値・不正値）、`/bin/sh` の `PT_INTERP` 判定（テスト用 ELF フィクスチャまたは注入可能な判定関数）。
- **`registry`（モック HTTP）**: `os`/`cpu`/`libc` 文字列・配列・欠落のパース、`optionalDependencies`（空配列含む）、`FetchVersionMeta`（スコープ付き URL エンコード・404・キャッシュヒット・キャッシュ破損時再取得）。
- **`resolver`（モック）**: 多プラットフォーム optional（`esbuild` 型）の全件解決、`libc` 補完（packument 経由 → バージョン単位で補完）、完全一致 fast path で packument を取得しないこと（取得回数をアサート）、ラッパーが `FetchVersionMeta` を委譲しない場合のフォールバック、optional 404 / 範囲不一致 → 警告スキップ、optional の 5xx/ネットワーク → エラー、dependencies と optionalDependencies の同名衝突（optional 優先）、`Optional` フラグ（required 到達優先・推移 optional）、ルート optional、決定性（実行ごと・並列度違いで同一結果）。
- **`lockfile`**: v2 の読み書き・ソート・省略規則、v1 読み込みが `ErrUnsupportedVersion`、`MatchesManifest` の optional 条件。
- **`pkgmgr` / `runner` / `globalpkg`（`Platform` 注入）**: `linux-x64(glibc)` / `linux-x64(musl)` / `darwin-arm64` / `win32-x64` の各ホストで**該当バイナリパッケージのみ**が `node_modules` に入り他は取得されない（ダウンロード回数アサート）、required 不一致でエラー（メッセージ検証）、optional 親が不適合のとき子孫も除外、`BuildLinkerGraph` が 3 経路で共通利用されること、`n1x` の旧マーカー環境が再構築されること、**ロックのホスト非依存性**（`Platform` を変えて同一ロック）、v1 ロックからの自動移行（stderr 通知 1 回）と `--frozen-lockfile` の案内付きエラー。
- **`store`/`linker` 回帰**: ネイティブバイナリ相当ファイル（`0755`）が `node_modules` 側でも実行可能であること。
- **実機 E2E（Docker `n1-test`、linux/amd64 glibc、実 npm レジストリ）**:
  1. `n1 init t && cd t && n1 add tsx` → `echo 'console.log("ok")' > a.ts` → `n1 x tsx a.ts` と `./node_modules/.bin/tsx a.ts` の両方が `ok` を出力
  2. `ls node_modules/@esbuild` が `linux-x64` のみ（他プラットフォームは存在しない）
  3. `n1x tsx a.ts`（プロジェクト外・`n1x` キャッシュ）／ `n1 add -g tsx && tsx a.ts`
  4. `n1 add vite` → `n1x vite --version`、`n1 add -D @biomejs/biome` → `n1x biome --version`
  5. `N1_LIBC=musl n1 add rollup` で `@rollup/rollup-linux-x64-musl` が選択され `-gnu` は入らない（実行はしない）
  6. 生成した `n1.lock` を別ホスト（macOS 等）へ持ち込み `n1 install --frozen-lockfile` が成功し、そのホスト用バイナリが入る（手動確認項目）
  7. v0.2.x で作成済みの `n1.lock`（v1）に対して `n1 install` → 再生成され `tsx` が動作
- **マージ前実レジストリ E2E CI（`.github/workflows/e2e.yml`、確定）**:
  - **通常 PR CI（`ci.yml`）**: モックテストを維持して速度・安定性を優先。
  - **E2E トリガー**: `pull_request`（`opened`, `synchronize`, `reopened`, `ready_for_review`、対象 `main`）で **Draft PR はスキップ**（`if: github.event_name != 'pull_request' || github.event.pull_request.draft == false`）＋ `workflow_dispatch`（手動実行可）。
  - **ジョブ構成（フル実機 3 OS）**:
    1. **`e2e-linux` (`ubuntu-latest`)**: `n1` ビルド → `n1 setup --no-modify-path` → `n1 node use -g 22` → プロジェクト内 `n1 add tsx` → `n1x tsx a.ts` ＆ `./node_modules/.bin/tsx a.ts` 実行（`"ok"`）＋ `node_modules/@esbuild` が `linux-x64` のみ検証 → **`package.json` + `n1.lock` を artifact アップロード** → プロジェクト外 `n1 add -g tsx` → `tsx a.ts` → `n1 list -g` → `n1 remove -g tsx` → `N1_LIBC=musl n1 add rollup`（`rollup-linux-x64-musl` のみ選択、`-gnu` 不在検証）→ `n1 add vite` (`n1x vite --version`) & `n1 add -D @biomejs/biome` (`n1x biome --version`)
    2. **`e2e-cross-platform` (`needs: [e2e-linux]`, matrix: `macos-latest`, `windows-latest`)**: `n1` ビルド → `n1 setup --no-modify-path` → `n1 node use -g 22` → Linux 生成の `package.json` + `n1.lock` をダウンロードして **`n1 install --frozen-lockfile`** 実行 → `n1x tsx a.ts`（`"ok"`）＋ `node_modules/@esbuild` に自 OS/CPU パッケージのみ（`darwin-arm64` / `win32-x64`）存在し `linux-x64` 不在を検証 → プロジェクト外 `n1 add -g tsx` → `tsx a.ts` → `n1 remove -g tsx` を検証。

### 6.13 リリース計画

- リリース順（追加プレリリースの有無・正式版タグ等）は実装およびマージ前 E2E 検証の完了後に決定する。
- リリースノートには「旧 `n1.lock`（v1）は初回 `n1 install` で自動的に v2 へ再生成される」「旧版で導入したグローバルパッケージは `n1 add -g <pkg>` で再インストールすると optional バイナリが入る」を記載する。

---

## 7. 実装ウェーブ & マルチエージェント分割計画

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

### Wave 5（機能 4: `optionalDependencies`＋`.github/workflows/e2e.yml`）

[coding-workflow.md](./coding-workflow.md) に基づき、ファイル境界が衝突しないよう事前にインターフェース（§6.5〜§6.9 の型・関数シグネチャ）を固定してから並列実装する。作業ブランチは引き続き `feat/phase2`（隔離 worktree は `feat/phase2` 起点）。

**Wave 5a（コア並列実装＋1対1レビュー）**

| 担当 | 対象ファイル（排他境界） | 実装内容 |
| :--- | :--- | :--- |
| **Coder E (`platform`)** | `internal/platform/{platform,libc_linux,libc_other}.go`（新設） | `Platform` / `Current` / `Matches` / `String`、GOOS・GOARCH マッピング、libc 検出（`PT_INTERP`）、`N1_LIBC` 上書き |
| **Coder F (`registry`+`project`)** | `internal/registry/registry.go`、`internal/project/project.go` | `VersionMeta` 拡張・`FetchVersionMeta`（バージョン manifest キャッシュ）、`PackageJSON.OptionalDependencies`（＋D6 の決定に応じ `Extra` 保持） |
| **Coder G (`resolver`+`lockfile`)** | `internal/resolver/resolver.go`、`internal/lockfile/lockfile.go` | optional エッジ解決・`libc` 補完・失敗ポリシー・`Optional` フラグ・`Result.Warnings`・`RootDeps{Required,Optional}`、`lockfile_version = 2` スキーマ・`MatchesManifest` 拡張・v1 の陳腐化扱い |

**Wave 5b（統合実装＋1対1レビュー。5a 統合後に着手）**

| 担当 | 対象ファイル | 実装内容 |
| :--- | :--- | :--- |
| **Coder H (`pkgmgr`/`runner`/`globalpkg`/`cli`)** | `internal/pkgmgr/pkgmgr.go`、`internal/runner/x.go`、`internal/globalpkg/manager.go`、`internal/cli/{add,remove,list}.go` | `BuildLinkerGraph`（ホスト適合フィルタ）への 3 経路統合、`Manager.Platform` 注入点、ダウンロード対象の絞り込み、進捗表示拡張、`prefetchedMetaFetcher` の `FetchVersionMeta` 委譲、`n1x` マーカー `.n1x-ready.v2`、v1 ロック移行メッセージ、`add`/`remove`/`list` の `optionalDependencies` 対応 |

**Wave 5c（独立テスト徹底型・機能毎並列）**

| 担当 | 対象ファイル | 検証観点 |
| :--- | :--- | :--- |
| **Tester I (`platform`)** | `internal/platform/platform_test.go` | §6.12 `platform` 項目 |
| **Tester J (`registry`+`project`)** | `internal/registry/registry_test.go`、`internal/project/project_test.go` | §6.12 `registry` 項目、`package.json` ラウンドトリップ（`optionalDependencies`・D6 の決定に応じ未知キー保持） |
| **Tester K (`resolver`+`lockfile`)** | `internal/resolver/resolver_test.go`、`internal/lockfile/lockfile_test.go` | §6.12 `resolver` / `lockfile` 項目（`esbuild` 型多プラットフォームのモックレジストリ、決定性、ホスト非依存） |
| **Tester L (`pkgmgr`/`runner`/`globalpkg`/`cli`)** | `internal/pkgmgr/pkgmgr_test.go`、`internal/runner/runner_test.go`、`internal/globalpkg/globalpkg_test.go`、`internal/cli/phase2_cli_test.go` | §6.12 `pkgmgr`/`runner`/`globalpkg` 項目（`Platform` 注入での 4 ホスト検証、`n1x` 旧マーカー再構築、v1 移行、`--frozen-lockfile` エラー）、`n1 list` の `OptionalDependencies:` 表示 |

**Wave 5d（統合ゲート＆実機検証）**

- `go vet ./...`、`govulncheck ./...`、`go test -count=1 -cover ./...`、6 ターゲットクロスコンパイル
- `docker build -t n1-test .` 再ビルド＋ §6.12 の実機 E2E（`tsx` / `vite` / `biome`・musl 選択・v1 移行）
- `.github/workflows/e2e.yml` の追加（Ready PR 自動実行＋`workflow_dispatch`、Linux 生成 `n1.lock` の macOS/Windows `--frozen-lockfile` クロス互換＋`tsx`/`vite`/`biome`/`musl` 検証）
- `README.md` / `README_JA.md`（制限事項から `optionalDependencies` を削除、`N1_LIBC` を環境変数表へ追加、`n1.lock` v2 の説明）/ `.agent/docs/SPEC.md` / `.agent/TASKS.md` / `.agent/MEMORY.md` 同期
- リリース手順（プレリリース有無・正式タグ等）は実装・マージ前検証完了後にユーザーと確定する
