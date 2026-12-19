# n1 Phase 3 設計・要件仕様書 (SPEC_PHASE3.md)

- **対象フェーズ**: Phase 3（`npm`/`npx` 透過シム・`peerDependencies` 自動解決＆`n1.lock` v3・依存管理コマンド `update`/`outdated`/`audit`・キャッシュ管理＆環境診断 `cache`/`doctor`）
- **作業ブランチ**: `feat/phase3`（`feat/phase2` から分岐。実装時の隔離 worktree は `feat/phase3` を起点とし、完了後 `feat/phase3` へ統合する）
- **最終更新日**: 2026-12-17
- **ステータス**: 完了（Wave 1〜4 全機能・1対1レビュー・独立テスト全18内部パッケージ PASS・6ターゲットクロスビルド・`n1-test` Docker 再ビルド＆実機 E2E 通過済み）
- **前提ドキュメント**: [SPEC.md](./SPEC.md)（Phase 1 MVP）、[SPEC_PHASE2.md](./SPEC_PHASE2.md)（Phase 2）、[CI_CD.md](./CI_CD.md)

---

## 1. Phase 3 スコープ概要・決定事項

### 1.1 スコープ（4 本柱）

1. **`npm` / `npx` 透過シム（Node.js 同梱版の囲い込み）**:
   - `~/.n1/bin/` に `npm` / `npx` シムをデフォルト自動生成（`n1 setup` / `n1 upgrade` で同期）。
   - アクティブな Node.js ツールチェーンに同梱された `npm-cli.js` / `npx-cli.js` を実 `node` バイナリ経由で完全透過実行する。
   - グローバルパッケージの予約保護名に `npm`, `npx` を追加する。
2. **`peerDependencies` 自動解決（pnpm / Bun 方式）＆ `n1.lock` v3**:
   - 依存パッケージおよび**ルート `package.json` 自身の非 optional な `peerDependencies`** を自動解決・インストールする（`peerDependenciesMeta.<pkg>.optional: true` は自動導入対象外）。
   - 既存依存とのバージョン不一致・衝突時はインストールを止めず、`stderr` に警告を出して続行する。
   - 自動解決した peer は `package.json` に書き込まず、`n1.lock`（`lockfile_version = 3`）と `node_modules` のみに反映する。
3. **依存管理コマンド**:
   - `n1 update [pkg...] [--latest] [-g|--global]`（エイリアス `up` は設けない）
   - `n1 outdated [pkg...] [-g|--global] [--json]`（更新ありでも終了コード `0`）
   - `n1 audit [--audit-level <low|moderate|high|critical>] [--fix [--force] [--dry-run]] [--json]`（脆弱性検査＋安全なレンジ内自動修正、`--force` で直接依存メジャー更新、`--dry-run` 対応）
4. **キャッシュ管理・環境診断**:
   - `n1 cache dir` / `n1 cache status [--json]` / `n1 cache clean [target...] [--dry-run]`（`toolchains/`・`global/` は絶対保護）
   - `n1 doctor [--fix] [--online] [--json]`（デフォルトはオフライン高速診断、`--fix` で安全な自動修復、`--online` でミラー・レジストリ疎通確認）

### 1.2 Phase 3 スコープ外（Phase 4 以降送り）

- `pnpm` / `yarn` / `corepack` のシム管理（Node v25+ では `corepack` が同梱対象外のため対象外）
- ライフサイクルスクリプト（`preinstall` / `install` / `postinstall` / `prepare` および `n1 run` の `pre`/`post` フック）
- 間接依存に対する強制バージョン上書き（`overrides` 機能 — `n1 audit --fix` で親の制約上解決できない間接依存の自動修正は手動対応対象として報告）
- `n1 cache prune`（ハードリンク参照数ベースの未使用ストア掃除）
- `n1 why`、Monorepo / Workspaces、`.npmrc` プライベート認証、`StrictLinker`、他ツールロックファイル互換

---

## 2. 機能 1: `npm` / `npx` 透過シム

### 2.1 概要・設計方針

Phase 1 では `node` と `n1x` のみシムを作成していたが、Node.js 未導入環境で `n1` だけを入れた場合に `npm publish`・`npm login`・`npm create ...`・外部ツール内部の `npx` 呼び出しが `command not found` で失敗する課題を解消するため、アクティブな Node.js ツールチェーン同梱の `npm` / `npx` を透過シム化する。

- **追加ダウンロード不要**: `~/.n1/toolchains/node-v<ver>-<os>-<arch>/` 内にすでに同梱されている `npm` / `npx` を直接参照する。
- **完全透過実行**: `n1.lock` の有無に関わらず警告やヒントを出さず、標準入出力・引数・終了コードをそのまま引き渡す。
- **クロスプラットフォーム堅牢性**: Windows の `npm.cmd` / `npx.cmd` を `cmd.exe` 経由で叩くと引数エスケープ問題や `Terminate batch job (Y/N)?` 問題が生じるため、全 OS 共通で **実 `node` バイナリから `npm-cli.js` / `npx-cli.js` を直接実行** する。

### 2.2 シム一覧・ディスパッチ（`internal/shim`, `cmd/n1`）

#### `internal/shim/install.go`

```go
// ShimNames lists all shims installed under ~/.n1/bin.
var ShimNames = []string{"node", "n1x", "npm", "npx"}
```

- `n1 setup` および `n1 upgrade`（`SyncShims: true`）で 4 シムすべてを自動生成・再同期する。
- Unix: シンボリックリンク（`~/.n1/bin/{node,n1x,npm,npx} -> <n1-exe>`）。
- Windows: ハードリンク（`~/.n1/bin/{node,n1x,npm,npx}.exe`）、失敗時コピーフォールバック。

#### `internal/shim/dispatch.go`

```go
const (
	ModeN1   Mode = "n1"
	ModeNode Mode = "node"
	ModeN1X  Mode = "n1x"
	ModeNPM  Mode = "npm"
	ModeNPX  Mode = "npx"
)
```

- `DetectMode(argv0 string) Mode`: 既存の正規化（パス区切り統一 → `path.Base` → 小文字化 → `.exe` 除去）に `"npm"` → `ModeNPM`、`"npx"` → `ModeNPX` を追加する。
- `cmd/n1/main.go`:
  - `ModeNode` → `shim.RunNodeShim(...)`
  - `ModeNPM` → `shim.RunBundledCLIShim(ctx, "npm", args, "", os.Stderr, shim.ExecBinary)`
  - `ModeNPX` → `shim.RunBundledCLIShim(ctx, "npx", args, "", os.Stderr, shim.ExecBinary)`
  - `ModeN1X` → `cli.ExecuteArgs(append([]string{"x"}, args...))`
  - `default` → `cli.Execute()`

#### 同梱 CLI スクリプトパス解決（`internal/toolchain/platform.go`, `internal/shim/dispatch.go`）

`toolchain.Platform` に以下のヘルパーを追加する：

```go
// BundledCLIRelPath returns the relative path inside a Node.js toolchain
// directory to the bundled JS entrypoint for "npm" or "npx".
//   Unix:    lib/node_modules/npm/bin/<tool>-cli.js
//   Windows: node_modules/npm/bin/<tool>-cli.js
func (p Platform) BundledCLIRelPath(tool string) (string, error)
```

`RunBundledCLIShim(ctx, tool, args, workDir, stderr, execFn)` の実行手順：
1. `tool` が `"npm"` または `"npx"` であることを検証（それ以外はエラー終了 `1`）。
2. `config.Load()` → `toolchain.NewManager(cfg).EnsureActive(ctx, workDir, stderr)` でアクティブな Node.js を解決（未導入時は自動取得）。
3. 自己再帰ガード：`sameExecutablePath(res.NodeBin, os.Executable())` で無限ループを防止。
4. エントリポイント解決：
   - 優先: `filepath.Join(res.Dir, platform.BundledCLIRelPath(tool))`（例: `<dir>/lib/node_modules/npm/bin/npm-cli.js` / Windows `<dir>/node_modules/npm/bin/npm-cli.js`）が存在すれば、`execFn(res.NodeBin, append([]string{cliJS}, args...), env)` を実行する。
   - フォールバック（カスタム配布や最小テストモック等で `-cli.js` が存在せず `bin/<tool>` 実行ファイルのみ置かれている場合）: `filepath.Join(res.BinDir, tool)`（Unix のみ）が存在し自己実行でなければ `execFn(fallbackBin, args, env)` を実行する。
   - いずれも存在しない場合は `n1: bundled <tool> not found in Node.js v<ver> (<dir>)` を `stderr` へ出力し終了コード `1`。
5. 環境変数: `env := PrependPath(os.Environ(), res.BinDir)` を設定し、`npm` が起動する子プロセスでも同バージョンの `node` が確実に使われるようにする。

### 2.3 グローバルパッケージ予約名保護（`internal/globalpkg`）

- 既存の予約保護名リスト（`n1`, `n1x`, `node`）に **`npm`**, **`npx`** を追加する（大文字小文字無視・`.cmd`/`.exe` 除去で判定）。
- ユーザーが `n1 add -g npm` のように予約コマンド名を提供するパッケージをグローバル導入しようとした場合、`ErrReservedBinName` で拒否し `~/.n1/bin/{npm,npx}` シムの上書き破壊を防ぐ。

---

## 3. 機能 2: `peerDependencies` 自動解決＆ `n1.lock` v3

### 3.1 レジストリ・マニフェスト型拡張

#### `internal/registry/registry.go`

npm abbreviated metadata（`Accept: application/vnd.npm.install-v1+json`）のレスポンスには `peerDependencies` と `peerDependenciesMeta` が標準で含まれるため、追加 HTTP リクエストなしで取得できる。

```go
// PeerDepMeta holds optional metadata for a peer dependency declaration.
type PeerDepMeta struct {
	Optional bool `json:"optional,omitempty" toml:"optional,omitempty"`
}

type VersionMeta struct {
	Name                 string                 `json:"name"`
	Version              string                 `json:"version"`
	Dependencies         map[string]string      `json:"dependencies,omitempty"`
	OptionalDependencies map[string]string      `json:"optionalDependencies,omitempty"`
	PeerDependencies     map[string]string      `json:"peerDependencies,omitempty"`
	PeerDependenciesMeta map[string]PeerDepMeta `json:"peerDependenciesMeta,omitempty"`
	OS                   []string               `json:"os,omitempty"`
	CPU                  []string               `json:"cpu,omitempty"`
	Libc                 []string               `json:"libc,omitempty"`
	Dist                 Dist                   `json:"dist"`
	Bin                  map[string]string      `json:"-"`
}
```

- `VersionMeta.UnmarshalJSON`:
  - `peerDependencies` は既存の `parseDependencies`（`null`・空オブジェクト・文字列以外値の防御）を通して安全にパースする。
  - `peerDependenciesMeta` は `null` や不正オブジェクトを許容する `parsePeerDependenciesMeta` でパースし、`Optional == true` のエントリのみ正規化保持する（メモリ・比較の簡潔化）。

#### `internal/project/project.go`

```go
// PeerDepMeta describes optional metadata in package.json peerDependenciesMeta.
type PeerDepMeta struct {
	Optional bool `json:"optional,omitempty"`
}

type PackageJSON struct {
	Name                 string                     `json:"name,omitempty"`
	Version              string                     `json:"version,omitempty"`
	Description          string                     `json:"description,omitempty"`
	Private              bool                       `json:"private,omitempty"`
	Scripts              map[string]string          `json:"scripts,omitempty"`
	Dependencies         map[string]string          `json:"dependencies,omitempty"`
	DevDependencies      map[string]string          `json:"devDependencies,omitempty"`
	OptionalDependencies map[string]string          `json:"optionalDependencies,omitempty"`
	PeerDependencies     map[string]string          `json:"peerDependencies,omitempty"`
	PeerDependenciesMeta map[string]PeerDepMeta     `json:"peerDependenciesMeta,omitempty"`
	Engines              *Engines                   `json:"engines,omitempty"`
	Bin                  any                        `json:"bin,omitempty"`
	Extra                map[string]json.RawMessage `json:"-"`
}
```

- `isKnownPackageJSONKey`・`UnmarshalJSON`・`MarshalJSON` に `"peerDependencies"` と `"peerDependenciesMeta"` を追加し、未知キー全保持（`Extra`）を維持する。
- **重要**: `n1 add` / `n1 install` / `n1 update` によって自動解決された peer 依存は **`package.json` には一切書き込まない**。

### 3.2 `peerDependencies` 解決アルゴリズム（`internal/resolver`）

#### 入力・出力型拡張

```go
type RootDeps struct {
	Required map[string]string               // dependencies + devDependencies
	Optional map[string]string               // optionalDependencies
	Peer     map[string]string               // root package.json peerDependencies
	PeerMeta map[string]registry.PeerDepMeta // root package.json peerDependenciesMeta
}

// PeerWarning describes an unmet or incompatible peer dependency detected during resolution.
type PeerWarning struct {
	Requester        string // "root" or "<name>@<version>"
	PeerName         string
	ExpectedRange    string
	InstalledVersion string // empty if omitted (e.g. unresolvable)
}

type Result struct {
	RootResolved map[string]string
	Packages     map[string]lockfile.Package
	Warnings     []string
	PeerWarnings []PeerWarning // 構造化警告（Warnings にも人間可読文字列を追加）
}
```

※ 既存の `Resolve(ctx, rootDeps map[string]string, ...)` は後方互換を維持し、`ResolveRoot(ctx, root RootDeps, ...)` を中心に拡張する。また `n1 update` の部分更新（未指定直接依存のピン維持）のため、既存の解決済みバージョンを優先ヒントとして渡せる `ResolveOptions`（例: `Preferred map[string]string` — レンジを満たす場合は優先バージョンを採用）も `resolver` に備える。

#### 解決アルゴリズム（2 フェーズ＋固定点反復）

決定論性（同じレジストリ状態なら常に同一グラフ・同一警告順）と循環耐性を保証するため、以下で解決する：

1. **Phase A（通常依存の解決）**:
   - 従来どおり `RootDeps.Required` および `RootDeps.Optional` から通常依存・`optionalDependencies` をすべて再帰解決し、初期の `RootResolved` と `Packages` を構築する。
   - 解決中に各パッケージの `PeerDependencies` / `PeerDependenciesMeta` 宣言をメタデータマップとして保持しておく。

2. **Phase B（`peerDependencies` 固定点反復解決）**:
   - 変更が発生しなくなるまで（最大反復回数 `maxPeerIterations = 32` を安全上限として）以下を繰り返す：
   - **Step B-1: ルート自身の `peerDependencies` 処理**（`Peer` キー昇順）:
     - `PeerMeta[peerName].Optional == true` の場合：
       - すでに `RootResolved[peerName]` が存在すればレンジ検証のみ行い、不一致なら警告記録。未導入ならスキップ（自動導入しない）。
     - 必須（非 optional）の場合：
       - `RootResolved[peerName]` がすでに存在する → レンジ検証。満たさなければ `PeerWarning` を記録し既存バージョンを維持（インストールは止めない）。
       - 未存在 → `MatchVersion(peerRange, meta)` で解決し、`RootResolved[peerName]` へ追加、そのパッケージ本体および配下依存（`dependencies` / `optionalDependencies`）を再帰解決して `Packages` へ組み込む。
   - **Step B-2: パッケージ側 `peerDependencies` の収集と解決**:
     - 現在 `Packages` に含まれる全ノードを `PackageKey(name, version)` 昇順に走査し、各ノードが宣言する `peerDependencies` を確認する（**ただし自パッケージ名と同一の自己 peer は現在ノードのバージョンで即充足**）。
     - 各 `(nodeKey, peerName, peerRange, isOptional)` について：
       1. **既存充足チェック（ホイスティング先＝`RootResolved[peerName]` または自ノードの直接 `dependencies` に存在するか）**:
          - `node.Dependencies[peerName]` がある場合はそのバージョン、なければ `RootResolved[peerName]`、さらに無ければ `Packages` 内に単一/ホイスティング予定のバージョンがあればそれを既存候補とする。
          - 既存候補 `actualVer` が見つかった場合：
            - `node.PeerDependencies[peerName] = actualVer` を記録。
            - `actualVer` が `peerRange` を満たさない場合は `PeerWarning` を記録（インストールは続行）。
            - `isOptional == true` で未導入の場合はスキップ（自動導入しない）。
       2. **未導入の必須 peer 要求を集約**:
          - まだグラフ上に存在しない必須（`!isOptional`）peer を `missingPeers[peerName]` として全要求元 `(requester, range)` のリストに集約する。
     - `missingPeers` の各 `peerName`（名前昇順）について解決する：
       - 複数パッケージが同じ `peerName` を要求している場合、**すべての要求レンジの共通積を満たす最高バージョン**を `meta.Versions` から探索する（例: `^18.0.0` と `>=18.2.0` → `18.3.1`）。
       - 共通積が空（例: `^18.0.0` と `^19.0.0` が同時に未導入で要求された場合）は、要求元リスト先頭（ソート順で決定的）のレンジで最高バージョンを解決し、満たされない他の要求元に対して `PeerWarning` を記録する。
       - 解決したバージョン `resolvedVer` を `RootResolved[peerName] = resolvedVer` に追加し、その配下の `dependencies` / `optionalDependencies` を再帰解決する。
       - すべての要求元ノードに `node.PeerDependencies[peerName] = resolvedVer` を記録する。
       - 新規パッケージが追加された場合、追加されたパッケージ自身が持つ `peerDependencies` も解決するため次の反復へ進む。
   - **Step B-3: 警告の重複排除・ソート・フォーマット**:
     - 全反復完了後、`PeerWarnings` を `(Requester, PeerName)` 昇順で重複排除・ソートし、人間可読な警告行を `Result.Warnings` へ追加する：
       ```text
       warning: unmet peer dependency: eslint-plugin-react@7.37.0 expects eslint@^8.0.0 || ^9.0.0, but 7.32.0 is installed
       ```

#### `optional` パッケージ配下の `peerDependencies` の扱い
- オプショナル依存（`p.Optional == true`）かつ**現在のホストプラットフォーム非互換**なパッケージが宣言する `peerDependencies` は、ホスト上でそもそもリンクされないため不要な自動導入や偽陽性警告を防ぐ必要がある。
- ただし `n1.lock` はクロスプラットフォーム全記録方式（Phase 2 D1）なので、**`p.Optional == true` のパッケージの `peerDependencies` は「すでにグラフに存在する場合のみエッジを張り、新規自動導入は行わない（かつ非互換ホスト向け optional からの警告も出さない）」** 方針とする。これにより Linux で macOS 専用 optional パッケージの peer を無駄に引き込む事故を完全に防ぐ。

### 3.3 `n1.lock` スキーマ更新（`lockfile_version = 3`）

#### `internal/lockfile/lockfile.go`

```go
const (
	LockfileName   = "n1.lock"
	CurrentVersion = 3
)

type PeerDepMeta struct {
	Optional bool `toml:"optional,omitempty"`
}

type Root struct {
	Name                 string                 `toml:"name,omitempty"`
	Dependencies         map[string]string      `toml:"dependencies,omitempty"`
	DevDependencies      map[string]string      `toml:"dev_dependencies,omitempty"`
	OptionalDependencies map[string]string      `toml:"optional_dependencies,omitempty"`
	PeerDependencies     map[string]string      `toml:"peer_dependencies,omitempty"`
	PeerDependenciesMeta map[string]PeerDepMeta `toml:"peer_dependencies_meta,omitempty"`
	Resolved             map[string]string      `toml:"resolved,omitempty"`
}

type Package struct {
	Name                 string            `toml:"name"`
	Version              string            `toml:"version"`
	Resolved             string            `toml:"resolved"`
	Integrity            string            `toml:"integrity,omitempty"`
	Optional             bool              `toml:"optional,omitempty"`
	OS                   []string          `toml:"os,omitempty"`
	CPU                  []string          `toml:"cpu,omitempty"`
	Libc                 []string          `toml:"libc,omitempty"`
	Bin                  map[string]string `toml:"bin,omitempty"`
	Dependencies         map[string]string `toml:"dependencies,omitempty"`
	OptionalDependencies map[string]string `toml:"optional_dependencies,omitempty"`
	PeerDependencies     map[string]string `toml:"peer_dependencies,omitempty"` // resolved exact versions
}
```

#### 正規化・一致判定・マイグレーション

- `Normalize()`:
  - `Root.PeerDependencies`・`Package.PeerDependencies` を `nilIfEmpty` で正規化。
  - `Root.PeerDependenciesMeta` は `Optional == true` のエントリのみ保持（空なら `nil`）。
- `MatchesManifest(pkg *project.PackageJSON) bool`:
  - `l.LockfileVersion == CurrentVersion`（`3`）であること。
  - `Dependencies` / `DevDependencies` / `OptionalDependencies` / `PeerDependencies` / `PeerDependenciesMeta`（正規化後）が `pkg` と厳密一致すること。
  - ルート必須 `PeerDependencies`（`!PeerDependenciesMeta[name].Optional`）も `l.Root.Resolved` に存在し、`pkgMap` に実体が存在すること。
  - 各パッケージの `PeerDependencies` に記録された `(depName, depVer)` も `pkgMap` に存在すること。
- **v2 → v3 マイグレーション**:
  - `n1 install`（通常時）: `Read` が `VersionError{Got: 2, Want: 3}`（または v1）を返した場合、`stderr` に `n1.lock uses version 2 (current is 3); re-resolving dependencies...` を出力し、自動再解決して v3 で上書き保存する。
  - `n1 install --frozen-lockfile`: `ErrFrozenLockfile` をラップしたエラーを返して終了コード `1` で失敗させる（Phase 2 の v1 → v2 と完全同一契約）。

### 3.4 全実行経路への反映

| 経路 | 変更点 |
| :--- | :--- |
| `internal/pkgmgr` (`BuildLinkerGraph`) | `Package.PeerDependencies` の解決済みバージョンも子エッジとして到達性チェックに含める（自動解決された peer は `RootResolved` にも載るため `HoistedLinker` がトップレベル `node_modules/<peer>` に単一配置し、全要求元パッケージから Node.js のモジュール探索規約どおりに解決される）。 |
| `internal/pkgmgr` (`Add` / `Install` / `Remove` / `Update`) | `RootDeps` に `Peer` / `PeerMeta` を渡す。解決時の `Warnings`（`PeerWarnings` 含む）を `ProgressWriter`（`stderr`）へ出力する。 |
| `internal/globalpkg` (`Add` / `Update`) | 単体パッケージ導入時にも必須 `peerDependencies` が自動解決され隔離 `node_modules` 内に配置される。 |
| `internal/runner` (`n1x` / `n1 x`) | `xReadyMarker` を `".n1x-ready.v3"` へ更新し、既存の v2 一時環境キャッシュを自動的に再構築する。 |
| `internal/cli` (`n1 list`) | ルート `package.json` に `peerDependencies` がある場合のみ `PeerDependencies:` セクションを追加表示する（`peerDependenciesMeta.<pkg>.optional: true` は `(optional)` 注記を併記）。 |

---

## 4. 機能 3: 依存管理コマンド（`update` / `outdated` / `audit`）

### 4.1 `n1 update`

#### コマンド仕様

```text
n1 update [pkg...] [--latest] [-g|--global]
```

- **エイリアス**: **なし**（`up` は登録しない）。
- **フラグ**:
  - `--latest`: SemVer レンジの制約を超えて最新安定版（`dist-tags.latest` 等）へ引き上げ、`package.json` のレンジも更新する（プロジェクトモード時）。
  - `-g`, `--global`: グローバル導入済みパッケージを更新する。

#### プロジェクトモード（`-g` なし）の動作

1. プロジェクトルートを探索し `package.json`（必須）と既存 `n1.lock`（任意）を読み込む。
2. 対象パッケージの決定：
   - **引数なし**: `package.json` の全宣言依存（`dependencies` / `devDependencies` / `optionalDependencies` / 非 optional `peerDependencies`）を対象とする。
   - **引数あり**: 指定された各 `<pkg>` が `package.json` のいずれかの依存セクションに存在することを検証する（存在しない場合は `ErrPackageNotInManifest` でエラー終了）。バージョン指定（`foo@2` 等）が混ざった場合は `n1 add` の案内付きエラーにする。
3. メタデータ取得: 更新対象パッケージ（および再解決対象）のメタデータは ETag 再検証（最新確認）を行い、キャッシュの古い情報だけで止まらないようにする。
4. 更新ロジック：
   - **通常（`--latest` なし）**:
     - `package.json` は一切変更しない。
     - 引数ありの場合、**未指定の直接依存は既存 `n1.lock` の解決済みバージョンを優先維持（`Preferred`）** し、指定パッケージ（およびその依存サブツリー）を宣言レンジ内の最新バージョンへ再解決する。
     - 引数なしの場合、全依存を宣言レンジ内の最新バージョンへ再解決する。
   - **`--latest` 指定時**:
     - 対象パッケージ（引数なし＝全直接依存、引数あり＝指定パッケージ）についてレジストリの `latest`（安定版）を解決し、`package.json` の該当宣言レンジを書き換える：
       - 既存レンジが `~` 始まり → `~<newVer>` を維持
       - 既存レンジが `^` 始まり、またはその他（固定バージョン・複雑レンジ等）→ `^<newVer>` へ更新
     - 更新後の `package.json` に基づき依存ツリーを再解決する（引数あり時は未指定直接依存の既存解決を優先維持）。
5. 差分ダウンロード・`n1.lock` (v3) 更新・`node_modules` リンクを実行する。
6. **出力 (`stdout`)**:
   - 変更があったパッケージ（直接依存および変更件数）を昇順表示：
     ```text
     Updated 2 packages in /path/to/project:
       lodash  4.17.20 -> 4.17.21
       vite    5.4.10 -> 6.0.3 (package.json: ^5.4.0 -> ^6.0.3)
     ```
   - 1 件もバージョン変化がなかった場合（ただし `node_modules` 未構築なら構築）：
     ```text
     All dependencies are up to date.
     ```

#### グローバルモード（`-g` / `--global`）の動作

- `globalpkg.Manager.Update(ctx context.Context, names []string) (*UpdateResult, error)` を新設する。
- 引数なし: `packages.toml` に登録された全パッケージを対象（0 件なら `No global packages installed.` を表示し終了コード `0`）。
- 引数あり: 指定されたパッケージ名がすべて `packages.toml` に存在することを検証（未導入があれば `ErrPackageNotInstalled`）。
- 各対象パッケージについて最新安定版（`MatchVersion("", meta)`）を解決：
  - すでに導入済み `entry.Version == latestVer` かつ隔離ディレクトリ内の `n1.lock` が v3 で健全ならスキップ（`UpToDate` に記録）。
  - 新しいバージョンがある場合は既存の隔離アトミックステージング＆ロールバック機構（`Add` と共通化）で安全に置換し、`packages.toml` の `Spec`（最新レンジ／空指定）と `Version`・`Bins`、および `~/.n1/bin/` シンボリックリンク／`.cmd` を再同期する。
- `--latest` が `-g` と同時に渡されてもエラーにせず同一動作（最新安定版へ更新）とする。
- **出力 (`stdout`)**:
  ```text
  Updated 1 global package:
    tsx  4.19.1 -> 4.20.0 (bins: tsx)
  ```
  （変化なし時は `All global packages are up to date.`）

---

### 4.2 `n1 outdated`

#### コマンド仕様

```text
n1 outdated [pkg...] [-g|--global] [--json]
```

- **終了コード**: 更新可能なパッケージがあっても **常に `0`**（プロジェクト未発見・引数不正・ネットワーク失敗等の実行エラー時のみ `1`）。
- **プロジェクトモード（`-g` なし）**:
  - `package.json` の全直接依存（`dependencies` / `devDependencies` / `optionalDependencies` / `peerDependencies`）と `n1.lock`（存在する場合）を読み込む。
  - 引数 `[pkg...]` が指定された場合は該当パッケージのみに絞り込む（`package.json` に未宣言の名前があればエラー）。
  - 並列（`DefaultConcurrency`）で対象パッケージの最新メタデータを取得し、各エントリの以下を算出する：
    - `Current`: `n1.lock` の `Root.Resolved[name]`（ロック不在・未解決時は `""`、表示は `(not installed)`）
    - `Wanted`: `package.json` の宣言レンジを満たす最新バージョン（`MatchVersion(declaredRange, meta)`）
    - `Latest`: `dist-tags["latest"]` または最新安定版（`MatchVersion("", meta)`）
    - `Type`: `"dependencies"` / `"devDependencies"` / `"optionalDependencies"` / `"peerDependencies"`
  - `Current != Wanted || Current != Latest` のエントリだけを `Package` 名昇順で抽出する。
- **グローバルモード（`-g` / `--global`）**:
  - `packages.toml` の導入済みパッケージ一覧（引数指定時は絞り込み、未導入指定はエラー）を対象に、各パッケージの `Current`（導入済み `Version`）と `Latest`（`Wanted` は `Spec` がバージョンレンジならその範囲内最新、空なら `Latest` と同一）を比較する。
  - `Type` は `"global"`。

#### 出力仕様

- **テキスト出力（デフォルト）**:
  - 更新対象あり（列幅を動的パディングで整列）：
    ```text
    Package    Current  Wanted   Latest  Type
    lodash     4.17.20  4.17.21  4.17.21 dependencies
    vite       5.4.10   5.4.11   6.0.3   devDependencies
    ```
  - 更新対象なし: `All packages are up to date.`
- **JSON 出力（`--json`）**:
  ```json
  [
    {
      "name": "vite",
      "current": "5.4.10",
      "wanted": "5.4.11",
      "latest": "6.0.3",
      "declared": "^5.4.0",
      "type": "devDependencies"
    }
  ]
  ```
  更新対象なし時は `[]`。

---

### 4.3 `n1 audit`（新規パッケージ `internal/audit` ＋ `internal/pkgmgr` 連携）

#### コマンド仕様

```text
n1 audit [--audit-level <low|moderate|high|critical>] [--fix] [--force] [--dry-run] [--json]
```

- **フラグ**:
  - `--audit-level`: 終了コード `1` とする最小深刻度（`low` / `moderate` / `high` / `critical`、デフォルト `low`、大小文字無視）。不正値はエラー。
  - `--fix`: 検知した脆弱性を安全なバージョンへ自動修正する（デフォルトは `package.json` の SemVer レンジ内で直接・間接依存を修正し、`package.json` は書き換えない）。
  - `--force`: `--fix` と併用時のみ有効。レンジ内では修正できない直接依存の脆弱性について、メジャーアップグレードを含む安全な最新安定版へ `package.json` のレンジも引き上げて修正する（破壊的変更を伴う可能性あり）。`--fix` なしで指定された場合はエラー。
  - `--dry-run`: `--fix` と併用時のみ有効。`package.json`・`n1.lock`・`node_modules` を一切変更せず、修正予定パッケージと修正後の見込みレポートを表示する。`--fix` なしで指定された場合はエラー。
  - `--json`: 構造化 JSON レポートを `stdout` へ出力する。

#### 通信仕様（npm Bulk Advisory API）

- 対象: プロジェクトの `n1.lock` 内の全 `Packages`（`n1.lock` が存在しない場合は `n1.lock not found; run "n1 install" first` でエラー終了。`Packages` が 0 件の場合は通信せず `0 vulnerabilities found.` で終了コード `0`）。
- エンドポイント: `POST <cfg.Registry>/-/npm/v1/security/advisories/bulk`
- リクエストボディ（キー・バージョン配列ともにソート済みで決定的）:
  ```json
  {
    "lodash": ["4.17.20"],
    "semver": ["5.7.1", "7.5.2"]
  }
  ```
- レスポンス仕様（npm レジストリ標準 Bulk Advisory 形式）:
  ```json
  {
    "lodash": [
      {
        "id": 1095452,
        "url": "https://github.com/advisories/GHSA-xxxx-xxxx-xxxx",
        "title": "Prototype Pollution in lodash",
        "severity": "high",
        "vulnerable_versions": "<4.17.21",
        "cwe": ["CWE-1321"],
        "cvss": { "score": 7.4, "vectorString": "..." }
      }
    ]
  }
  ```
- エラーハンドリング:
  - HTTP `404` / `405` / `501`: `registry does not support bulk security audit endpoint (<url>)`
  - タイムアウト（デフォルト 30 秒）・接続エラー・不正 JSON は明確なエラーを返す。

#### 公開型・出力・終了コード（`internal/audit`）

```go
package audit

type Severity string

const (
	SeverityInfo     Severity = "info"
	SeverityLow      Severity = "low"
	SeverityModerate Severity = "moderate"
	SeverityHigh     Severity = "high"
	SeverityCritical Severity = "critical"
)

type Finding struct {
	ID                 int      `json:"id"`
	Package            string   `json:"package"`
	InstalledVersions  []string `json:"installed_versions"`
	Severity           Severity `json:"severity"`
	Title              string   `json:"title"`
	URL                string   `json:"url"`
	VulnerableVersions string   `json:"vulnerable_versions"`
}

type Summary struct {
	Info     int `json:"info"`
	Low      int `json:"low"`
	Moderate int `json:"moderate"`
	High     int `json:"high"`
	Critical int `json:"critical"`
	Total    int `json:"total"`
}

type Report struct {
	PackagesScanned int       `json:"packages_scanned"`
	AuditLevel      Severity  `json:"audit_level"`
	Summary         Summary   `json:"summary"`
	Findings        []Finding `json:"findings"`
}
```

- **ソート順**: `Severity` 降順（`critical > high > moderate > low > info`）→ `Package` 昇順 → `ID` 昇順。同一 `(Package, ID)` は重複排除。
- **テキスト出力例**:
  ```text
  HIGH      lodash (4.17.20)
            Prototype Pollution in lodash
            Vulnerable: <4.17.21
            More info:  https://github.com/advisories/GHSA-xxxx-xxxx-xxxx

  Found 1 vulnerability (0 critical, 1 high, 0 moderate, 0 low) across 42 packages.
  Run "n1 audit --fix" to fix vulnerabilities within allowed ranges, or "n1 audit --fix --force" to allow major upgrades.
  ```
  脆弱性 0 件時: `No vulnerabilities found across 42 packages.`
- **終了コード**: `AuditLevel` 以上の脆弱性が 1 件以上あれば **`1`**（`runner.ExitCodeError{Code: 1}` を利用し、`stderr` に余計な `Error:` 行を二重出力しない）、なければ **`0`**。

#### `--fix` 自動修正アルゴリズム（`pkgmgr.Manager.AuditFix`）

1. **初回スキャン**: 現在の `n1.lock` に対して Bulk Advisory API で検査し `beforeReport` を取得する。脆弱性が 0 件なら何も変更せず終了コード `0` で終了する。
2. **回避レンジ構築**: `beforeReport.Findings` からパッケージ名ごとに脆弱レンジ一覧（`AvoidRanges[pkgName] = []string{finding.VulnerableVersions...}`）を集約する。
3. **ステップ A — 安全なレンジ内修正（デフォルト `--fix`）**:
   - `package.json` の宣言レンジは維持したまま、`resolver.ResolveOptions` に以下を渡して再解決する：
     - `Preferred`: 脆弱でない既存パッケージの解決済みバージョンを優先維持（無関係なパッケージの意図しない変動を抑制）。
     - `AvoidRanges`: 脆弱パッケージについては宣言レンジを満たすバージョンのうち、すべての `AvoidRanges[pkg]` に**該当しない**最新安定版を選択する（レンジ内に安全なバージョンが 1 つも存在しない場合は現状バージョンにフォールバックし、残件として扱う）。
   - 直接依存だけでなく、親のレンジ内で安全なパッチ／マイナー版が存在する**間接依存**も自動的に修正される。
4. **ステップ B — 直接依存のメジャーアップグレード（`--fix --force` 併用時のみ）**:
   - ステップ A の結果になお脆弱バージョンが残るパッケージを抽出し、以下に該当する直接依存（`dependencies` / `devDependencies` / `optionalDependencies` / 非 optional `peerDependencies`）を探索する：
     - 直接依存パッケージ自身が脆弱な場合、またはその直接依存の配下に脆弱な間接依存が存在する場合。
   - レジストリから安全な最新安定版（`AvoidRanges` 非該当、メジャー更新含む）を探し、候補の `package.json`（インメモリコピー）のレンジを書き換えて（`~` 始まりは `~<newVer>`、その他は `^<newVer>`）再解決する。
   - **修正不能な間接依存の扱い**: 親パッケージの最新版でもなお脆弱な間接依存に縛られている場合（`overrides` が必要なケース）は無理に依存を破壊せず、`Unfixable` として「親パッケージの更新待ち・手動対応が必要」とレポートに明示する。
5. **`--dry-run` 時**:
   - `package.json`・`n1.lock`・`node_modules` へ一切書き込まず、計算した更新差分（`Updated`）および再解決後ロックに対する再スキャン結果（`After`）を出力して終了する。
6. **実適用＆再検証**:
   - 変更があれば `package.json`（`--force` で変更された場合のみ）・`n1.lock` (v3)・`node_modules` を更新する。
   - 更新後の `n1.lock` に対して再度 Bulk Advisory API を呼び出して `afterReport` を確定する。
   - 終了コード：`afterReport` で `--audit-level` 以上の脆弱性が 1 件以上残っていれば **`1`**、すべて解消（または閾値未満）なら **`0`**。

#### `--fix` 公開型・出力例（`internal/audit` / `internal/pkgmgr`）

```go
type AuditFixChange struct {
	Package     string `json:"package"`
	From        string `json:"from"`
	To          string `json:"to"`
	Direct      bool   `json:"direct"`
	MajorChange bool   `json:"major_change,omitempty"`
	OldRange    string `json:"old_range,omitempty"`
	NewRange    string `json:"new_range,omitempty"`
}

type AuditFixReport struct {
	DryRun          bool             `json:"dry_run"`
	Force           bool             `json:"force"`
	ManifestChanged bool             `json:"manifest_changed"`
	Changes         []AuditFixChange `json:"changes"`
	Unfixable       []Finding        `json:"unfixable,omitempty"`
	Before          Report           `json:"before"`
	After           Report           `json:"after"`
}
```

テキスト出力例（`n1 audit --fix`）：
```text
Fixed 1 vulnerability by updating 1 package:
  lodash  4.17.20 -> 4.17.21

Remaining vulnerabilities: 0 (was 1).
```
メジャー更新が必要な残件がある場合：
```text
Remaining vulnerabilities: 1 (0 critical, 1 high, 0 moderate, 0 low).
  HIGH  foo (1.2.0) — requires major upgrade; run "n1 audit --fix --force" or update manually.
```

---

## 5. 機能 4: キャッシュ管理・環境診断（`cache` / `doctor`）

### 5.1 `n1 cache`（新規パッケージ `internal/cachemgr`）

#### 管理対象 5 領域と絶対保護領域

| ターゲット名 | パス（`*config.Config`） | 内容 |
| :--- | :--- | :--- |
| `metadata` | `cfg.MetadataCacheDir()` (`cache/metadata`) | npm メタデータ JSON / ETag キャッシュ |
| `store` | `cfg.StoreDir()` (`cache/store`) | 展開済みパッケージストア（ハードリンク元） |
| `x` | `cfg.XCacheDir()` (`cache/x`) | `n1x` 一時隔離環境キャッシュ |
| `node-index` | `cfg.NodeIndexCacheFile()` (`cache/node-index.json` + 関連 `.meta` 等) | Node.js 配布インデックスキャッシュ |
| `tmp` | `cfg.TmpDir()` (`tmp`) | DL・アトミック展開用一時領域 |

- **絶対保護（絶対に削除しない）**:
  - `cfg.ToolchainsDir()`（導入済み Node.js 本体）
  - `cfg.GlobalDir()`（導入済みグローバルパッケージ）
  - `cfg.BinDir()`（`n1` 本体・シム・グローバル公開コマンド）
  - `cfg.DefaultVersionFile()`（グローバルデフォルト Node 設定）
- **ハードリンク安全性**: `cache/store/` を削除しても、すでに `node_modules/` へハードリンク済みのファイル実体（inode）は OS により保持されるため、既存プロジェクトの `node_modules` は破壊されない（次回インストール時に再取得されるのみ）。

#### サブコマンド仕様

1. **`n1 cache dir`**:
   - `cfg.CacheDir()` の絶対パスを 1 行で `stdout` へ出力する。引数なし。
2. **`n1 cache status [--json]`**:
   - 5 領域それぞれのパス・エントリ数（`metadata`/`store`/`x`/`tmp` は直下エントリ数、`node-index` はファイル存在時 1 / 不在時 0）・バイトサイズおよび合計を算出・表示する。
   - 存在しないディレクトリ／ファイルはサイズ `0 B`・エントリ `0` として正常扱い（エラーにしない）。
   - テキスト出力例：
     ```text
     Cache root: /home/user/.n1/cache

     Target      Entries      Size  Path
     metadata         48   1.2 MiB  /home/user/.n1/cache/metadata
     store           112  84.5 MiB  /home/user/.n1/cache/store
     x                 3  12.1 MiB  /home/user/.n1/cache/x
     node-index        1   412 KiB  /home/user/.n1/cache/node-index.json
     tmp               0       0 B  /home/user/.n1/tmp

     Total: 98.2 MiB
     ```
3. **`n1 cache clean [target...] [--dry-run]`**:
   - 引数なし: 5 領域すべてを対象とする。
   - 引数あり: `metadata`, `store`, `x`, `node-index`, `tmp` の中から 1 つ以上を指定（重複は自動排除、未知ターゲット名は有効名一覧付きエラー）。
   - `--dry-run`: 実ファイルを一切削除せず、削除対象領域ごとのエントリ数・解放予定容量を表示する。
   - 実削除時: 各ディレクトリの中身を削除してディレクトリ自体は `0o755` で維持（`node-index` は対象キャッシュファイルのみ削除）。削除したエントリ数と解放バイト数を表示する。

#### 公開型（`internal/cachemgr`）

```go
package cachemgr

type Target string

const (
	TargetMetadata  Target = "metadata"
	TargetStore     Target = "store"
	TargetX         Target = "x"
	TargetNodeIndex Target = "node-index"
	TargetTmp       Target = "tmp"
)

var AllTargets = []Target{TargetMetadata, TargetStore, TargetX, TargetNodeIndex, TargetTmp}

type AreaStatus struct {
	Target  Target `json:"target"`
	Path    string `json:"path"`
	Entries int    `json:"entries"`
	Bytes   int64  `json:"bytes"`
}

type StatusReport struct {
	CacheDir   string       `json:"cache_dir"`
	Areas      []AreaStatus `json:"areas"`
	TotalBytes int64        `json:"total_bytes"`
}

type CleanReport struct {
	DryRun     bool         `json:"dry_run"`
	Areas      []AreaStatus `json:"areas"`
	FreedBytes int64        `json:"freed_bytes"`
}
```

---

### 5.2 `n1 doctor`（新規パッケージ `internal/doctor`）

#### コマンド仕様

```text
n1 doctor [--fix] [--online] [--json]
```

- **デフォルト**: オフライン高速診断（ネットワークアクセスなし）。
- **`--fix`**: 安全で副作用が限定的な項目のみ自動修復し、修復後に再検証したステータス（`fixed` / `ok` / `fail`）を報告する。
- **`--online`**: Node.js ミラーと npm レジストリへの疎通チェックを追加実行する。
- **`--json`**: 診断レポートを JSON 出力する。
- **終了コード**: 最終レポートに `StatusFail` が 1 件以上残っていれば **`1`**（`runner.ExitCodeError{Code: 1}`）、`ok` / `fixed` / `warn` のみなら **`0`**。

#### 診断チェック項目一覧

| ID | 検査内容 | 判定基準 | `--fix` での自動修復 |
| :--- | :--- | :--- | :--- |
| `home` | `N1_HOME` および必須サブディレクトリ（`bin`, `toolchains`, `cache/*`, `tmp`, `global/*`）の存在・ディレクトリ種別・書き込み権限 | 欠損や非ディレクトリなら `fail` | `cfg.EnsureDirs()` で欠損ディレクトリを自動作成（権限エラー・ファイル衝突は修復不可 `fail`） |
| `path` | `PATH` 環境変数に `cfg.BinDir()` が含まれるか、さらに `exec.LookPath` で `node` / `npm` / `npx` / `n1x` が `cfg.BinDir()` 側を解決するか | `cfg.BinDir()` 未登録は `warn`（`n1 setup` 案内）。登録済みだが他パス（nvm/システム Node 等）が先にヒットする場合は `warn`（競合先パスと優先順案内）。すべて `cfg.BinDir()` なら `ok` | 自動変更しない（シェル設定書換は明示的な `n1 setup` に委ねる） |
| `shims` | `~/.n1/bin/{node,n1x,npm,npx}`（Windows は `.exe`）の存在・リンク切れ・現在の `n1` 実行ファイルとの一致 | 欠損・リンク切れ・別バイナリ参照は `fail` | `shim.InstallShims(cfg.BinDir(), exePath)` で 4 シムを再同期（`fixed`） |
| `node` | `~/.n1/default-version` の妥当性、現在ディレクトリでのアクティブ Node 解決（オフライン `ResolveActive`）、導入済みなら実 `node` バイナリと `npm-cli.js` の存在確認 | `default-version` が不正書式なら `fail`。導入済み Node の実バイナリ欠損なら `fail`。未導入バージョン指定中は `warn`（次回実行時自動取得される旨案内） | 自動削除・自動ダウンロードは行わない（案内のみ） |
| `global` | `~/.n1/global/packages.toml` の構文、各パッケージ隔離ディレクトリ存在、`~/.n1/bin/<cmd>` 公開リンクの有効性（リンク切れ・予約名衝突なし） | マニフェスト破損は `fail`。隔離ディレクトリ欠損は `fail`。公開リンク切れは `warn`/`fail` | 隔離ディレクトリが健全で公開リンクのみ欠損/リンク切れの場合、安全に再リンク（それ以外は `n1 add -g` / `remove -g` を案内） |
| `tmp` | `cfg.TmpDir()` 内の残留一時ファイル・ディレクトリ有無 | 残留ありは `warn`（件数・サイズ表示） | `cfg.TmpDir()` の中身を自動削除（`fixed`） |
| `project` | カレントまたは親ディレクトリに `package.json` がある場合のみ実施：`package.json` 構文、`n1.lock` 存在・バージョン v3・`MatchesManifest`、`node_modules` 存在 | プロジェクト外では `ok`（skipped 扱いまたは簡潔表示）。`package.json` 構文エラーは `fail`。`n1.lock` 不在・旧バージョン・不一致・`node_modules` 不在は `warn`（`n1 install` 案内） | 自動 `install` は行わない（ネットワーク・プロジェクト変更を伴うため） |
| `online` | **`--online` 指定時のみ**：`${N1_NODE_MIRROR}/index.json`（HEAD またはレンジ GET）と `${N1_REGISTRY}/-/ping`（フォールバックでルート HEAD）へ 10 秒タイムアウトで疎通確認 | HTTP 2xx/3xx（レジストリ ping は 200）で `ok`＋レイテンシ表示。失敗時は `fail` | なし |

#### 公開型・出力例（`internal/doctor`）

```go
package doctor

type Status string

const (
	StatusOK    Status = "ok"
	StatusWarn  Status = "warn"
	StatusFail  Status = "fail"
	StatusFixed Status = "fixed"
)

type CheckResult struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Status  Status `json:"status"`
	Message string `json:"message"`
	Hint    string `json:"hint,omitempty"`
}

type Report struct {
	Version string        `json:"version"`
	Home    string        `json:"home"`
	Checks  []CheckResult `json:"checks"`
	OK      int           `json:"ok"`
	Fixed   int           `json:"fixed"`
	Warn    int           `json:"warn"`
	Fail    int           `json:"fail"`
}
```

テキスト出力例：
```text
n1 doctor (v0.3.0)

[OK]    home     N1_HOME directories are healthy (/home/user/.n1)
[OK]    path     ~/.n1/bin precedes other node/npm installations on PATH
[FIXED] shims    Re-synced shims in /home/user/.n1/bin (node, n1x, npm, npx)
[OK]    node     Active Node.js v24.1.0 (source: .node-version, installed)
[OK]    global   2 global packages verified
[OK]    tmp      No leftover temporary files
[WARN]  project  n1.lock is version 2 (current is 3)
        hint:    Run "n1 install" to migrate n1.lock to version 3

Summary: 5 ok, 1 fixed, 1 warn, 0 fail
```

---

## 6. パッケージ構成・影響範囲・実装 Wave 計画

### 6.1 変更・新規パッケージ一覧

| パッケージ | 種別 | 主な変更内容 |
| :--- | :--- | :--- |
| `internal/toolchain` | 拡張 | `Platform.BundledCLIRelPath("npm"\|"npx")` 追加 |
| `internal/shim` | 拡張 | `ShimNames` に `npm`/`npx` 追加、`ModeNPM`/`ModeNPX`、`RunBundledCLIShim` 実装 |
| `cmd/n1` | 拡張 | `ModeNPM` / `ModeNPX` ディスパッチ接続 |
| `internal/registry` | 拡張 | `PeerDepMeta`、`VersionMeta.{PeerDependencies,PeerDependenciesMeta}` パース対応 |
| `internal/project` | 拡張 | `PeerDepMeta`、`PackageJSON.{PeerDependencies,PeerDependenciesMeta}` 読み書き対応 |
| `internal/lockfile` | 拡張 | `CurrentVersion = 3`、`Root`/`Package` へ peer フィールド追加、`MatchesManifest` 更新 |
| `internal/resolver` | 拡張 | `RootDeps.{Peer,PeerMeta}`、`PeerWarning`、2 フェーズ＋固定点反復 peer 自動解決、`Preferred` 優先ヒント＋`AvoidRanges` 脆弱回避条件対応 |
| `internal/pkgmgr` | 拡張 | `BuildLinkerGraph` の peer エッジ対応、v2→v3 自動移行、警告出力、`Update` / `Outdated` / `AuditFix` メソッド追加 |
| `internal/globalpkg` | 拡張 | 予約名に `npm`/`npx` 追加、peer 解決連携、`Update` / `Outdated` メソッド追加 |
| `internal/runner` | 拡張 | `xReadyMarker = ".n1x-ready.v3"` 更新 |
| `internal/audit` | **新規** | npm Bulk Advisory API クライアント・集計・ソート・深刻度判定・レポート構造体 |
| `internal/cachemgr` | **新規** | 5 領域キャッシュ計測・安全クリーン・`--dry-run` 実装 |
| `internal/doctor` | **新規** | 環境診断エンジン（7 オフライン項目＋1 オンライン項目、`--fix` 自動修復） |
| `internal/cli` | 拡張 | `update`, `outdated`, `audit`, `cache` (`dir`/`status`/`clean`), `doctor` サブコマンド追加、`list` に `PeerDependencies:` 追加 |
| ドキュメント・CI | 拡張 | `README.md`, `README_JA.md`, `.github/workflows/e2e.yml`, `.agent/{MEMORY,TASKS,docs/README}.md` 更新 |

### 6.2 推奨実装 Wave 分割（マルチエージェント並列体制）

データモデルの依存関係に沿って 4 Wave で進める（各 Wave で 1 対 1 コードレビュー＋独立テスト実施）：

- **Wave 1（基盤・並列 4 ライン）**:
  - W1-A: `npm` / `npx` 透過シム一式（`toolchain`, `shim`, `cmd/n1`, `globalpkg` 予約名）
  - W1-B: `peerDependencies` データモデル層（`registry`, `project`, `lockfile` v3）
  - W1-C: `internal/audit` 新規実装
  - W1-D: `internal/cachemgr` 新規実装
- **Wave 2（コアロジック・並列 2 ライン）**:
  - W2-A: `internal/resolver` の `peerDependencies` 自動解決＋`Preferred` / `AvoidRanges` オプション実装（W1-B 依存）
  - W2-B: `internal/doctor` 新規実装（W1-A 依存）
- **Wave 3（オーケストレーション・並列 2 ライン）**:
  - W3-A: `internal/pkgmgr`（`BuildLinkerGraph` peer 対応・v2→v3 移行・`Update`・`Outdated`・`AuditFix`）＋`internal/runner`（`.n1x-ready.v3`）
  - W3-B: `internal/globalpkg`（peer 対応・`Update`・`Outdated`）
- **Wave 4（CLI 配線・ドキュメント・統合ゲート＆実機 E2E）**:
  - W4-A: `internal/cli` 全新規コマンド配線（`update`, `outdated`, `audit`, `cache`, `doctor`, `list` 更新）
  - W4-B: `README.md` / `README_JA.md` / `.github/workflows/e2e.yml` 更新
  - 統合ゲート: `go test -count=1 -cover ./...`、`govulncheck ./...`、6 ターゲットクロスコンパイル、`docker build -t n1-test .` 再ビルド＆Docker 実機 E2E 検証

---

## 7. 完了条件 (DoD) & 検証マトリクス

以下をすべて満たした時点で Phase 3 完了とする：

1. **機能 1 (`npm`/`npx` シム)**:
   - `n1 setup` / `n1 upgrade` で `node`, `n1x`, `npm`, `npx` の 4 シムが生成される。
   - `npm -v` / `npx --version` がアクティブな Node.js 同梱版へ透過実行され、`.node-version` 切替に連動する。
   - `n1 add -g` で `npm` / `npx` コマンド名を持つパッケージが `ErrReservedBinName` で拒否される。
2. **機能 2 (`peerDependencies` & `n1.lock` v3)**:
   - 未導入の必須 peer（例: `react-dom` → `react`、`eslint-plugin-*` → `eslint`）が自動解決され `node_modules` に配置され、`package.json` には書き込まれない。
   - `peerDependenciesMeta.<pkg>.optional: true` は自動導入されない。
   - 既存依存との peer バージョン不一致時はインストールが成功し、`stderr` に明確な警告が出力される。
   - ルート自身の `package.json` の必須 `peerDependencies` も自動解決される。
   - 循環 peer 依存で無限ループせず決定論的に収束する。
   - `n1.lock` が `lockfile_version = 3` で出力され、v2 ロックファイルは通常 `n1 install` で自動移行、`--frozen-lockfile` でエラーとなる。
3. **機能 3 (`update` / `outdated` / `audit`)**:
   - `n1 update`（`up` エイリアスなし）がレンジ内更新（`package.json` 不変）、`--latest` でメジャー含む更新＆`package.json` 更新、`-g` でグローバル更新を行える。
   - `n1 outdated` が `Current`/`Wanted`/`Latest`/`Type` を表示し、`-g` / `--json` に対応し、更新対象があっても終了コード `0` を返す。
   - `n1 audit` が Bulk Advisory API モックおよび実 npm レジストリで動作し、`--audit-level` / `--json` / 終了コード（`0` / `1`）に加え、`--fix`（安全なレンジ内自動修正・`package.json` 不変）、`--fix --force`（直接依存メジャー更新＆`package.json` 書き換え）、`--fix --dry-run`、修正後再スキャンが仕様どおりに機能する。
4. **機能 4 (`cache` / `doctor`)**:
   - `n1 cache dir` / `status` / `clean [target...] [--dry-run]` が動作し、`toolchains/`・`global/`・`bin/`・`default-version` を一切変更しない。
   - `n1 doctor` がオフライン診断・`--fix` 自動修復（壊れたシム修復、欠損 dir 作成、`tmp/` 掃除）・`--online` 疎通確認・`--json`・終了コード判定をすべて満たす。
5. **品質ゲート**:
   - 全内部パッケージの独立テスト＋単体テストが全件 PASS（ローカル `go test -count=1 -cover ./...`、CI 3 OS `-race`）。
   - `govulncheck ./...` が脆弱性 0 件。
   - 6 ターゲット（`linux`/`darwin`/`windows` × `amd64`/`arm64`）のクロスコンパイルがすべて成功。
   - `docker build -t n1-test .` で検証イメージを再ビルドし、Docker サンドボックス上で実 npm レジストリ＆実 Node.js によるフル E2E（`npm -v`、`npx`、`react-dom` 等の peer 自動解決、`update`、`outdated`、`audit`、`cache`、`doctor`）がすべて通過する。
