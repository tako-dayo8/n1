# n1 CI/CD・リリース配布設計書 (CI_CD.md)

- **対象フェーズ**: CI/CD Phase 1（純 GitHub Actions ベースライン＋ワンライナーインストーラ配布）
- **策定日**: 2026-12-08
- **ステータス**: Phase 1 完了（GitHub Actions `ci.yml` 全ジョブグリーン・`v0.1.0-rc.1` 実機疎通・初回正式版 `v0.1.0` タグリリース済み）

---

## 1. 設計方針・前提条件

### 1.1 目的
1. **継続的インテグレーション (CI)**
   - ローカル環境では未検証の `go test -race`（C コンパイラ要）および Windows / macOS 実機での挙動（`syscall.Exec` / `.cmd` ラッパー / パス正規化）を自動検証する。
   - 静的解析・脆弱性検査・クロスコンパイル・インストーラスクリプト検証を PR / `main` push ごとにゲート化する。
2. **継続的デリバリー (CD)**
   - **Go も Node.js も不要**で導入できるよう、6 ターゲット向けの単一静的バイナリおよび `uv` ライクなワンライナーインストーラ（`install.sh` / `install.ps1`）を **GitHub Releases** へ自動公開する。

### 1.2 本プロジェクト固有の技術制約・前提
- **実装方式（案A：純 GitHub Actions）**:
  - 本リポジトリは Git オブジェクトフォーマットが **`sha256`**（`--object-format=sha256`）であるため、サードパーティ製リリースツール（内部で古い `go-git` 等を使うもの）との互換性リスクを避け、公式 Git + `go` + `gh` CLI 中心の透明性の高い構成を採用する。
- **Go バージョン整合**:
  - すべてのワークフローで `actions/setup-go` に `go-version-file: go.mod` を指定し、ローカル環境と CI の Go バージョン差異を防ぐ。
- **最小権限の原則**:
  - ワークフロー既定は `permissions: contents: read` とし、リリース公開ジョブのみ必要権限（`contents: write`, `id-token: write`, `attestations: write`）を付与する。
- **バージョン埋め込み**:
  - `internal/cli/root.go` の `var Version` に対し、ビルド時 `-ldflags="-s -w -X github.com/tako-dayo8/n1/internal/cli.Version=${VERSION}"` でタグバージョンを注入する。

---

## 2. バージョニング・成果物命名規約

| 項目 | 規約 | 例 |
| :--- | :--- | :--- |
| **Git タグ** | `v<SemVer>` | `v0.1.0`, `v0.2.0-rc.1` |
| **埋め込みバージョン (`n1 --version`)** | `<SemVer>`（先頭 `v` を除去。既定 `0.1.0-dev` と整合） | `0.1.0`, `0.2.0-rc.1` |
| **Unix アーカイブ** | `n1_<version>_<os>_<arch>.tar.gz` | `n1_0.1.0_linux_amd64.tar.gz` |
| **Windows アーカイブ** | `n1_<version>_windows_<arch>.zip` | `n1_0.1.0_windows_amd64.zip` |
| **アーカイブ同梱ファイル** | バイナリ本体（`n1` / `n1.exe`）、`LICENSE`、`README.md`（ルート直下配置） | — |
| **チェックサムファイル** | `SHA256SUMS.txt`（`sha256sum` 互換：`<64桁hex>  <filename>`、ファイル名昇順） | — |
| **インストーラ資産** | `install.sh`、`install.ps1`（GitHub Releases アセットとして直接公開） | — |

### ビルド対象 6 ターゲット

| `GOOS` | `GOARCH` | バイナリ名 | アーカイブ形式 |
| :--- | :--- | :--- | :--- |
| `linux` | `amd64` | `n1` | `.tar.gz` |
| `linux` | `arm64` | `n1` | `.tar.gz` |
| `darwin` | `amd64` | `n1` | `.tar.gz` |
| `darwin` | `arm64` | `n1` | `.tar.gz` |
| `windows` | `amd64` | `n1.exe` | `.zip` |
| `windows` | `arm64` | `n1.exe` | `.zip` |

---

## 3. CI ワークフロー設計（`.github/workflows/ci.yml`）

### 3.1 トリガー・共通設定
- **トリガー**:
  - `push`（`branches: [main]`）
  - `pull_request`（`branches: [main]`）
  - `workflow_dispatch`
- **Concurrency**: 同一 PR / ブランチの古い実行を自動キャンセル（`cancel-in-progress: true`、`main` 上はキャンセルしない設計も可）。
- **権限**: `permissions: contents: read`

### 3.2 ジョブ構成

1. **`lint` (`ubuntu-latest`)**
   - `go vet ./...`
   - `golangci-lint`（設定ファイル `.golangci.yml` を適用）
   - `govulncheck ./...`（標準ライブラリ・依存モジュールの既知脆弱性チェック）
   - `go mod tidy` 整合チェック（実行後に `git diff --exit-code go.mod go.sum` で差分ゼロを確認）
   - `shellcheck scripts/install.sh`（POSIX シェル静的解析）

2. **`test`（マトリクス：`ubuntu-latest`, `macos-latest`, `windows-latest`）**
   - `go test -race -count=1 -cover ./...`
   - Linux / macOS / Windows の実環境上で、並列ダウンロード・アトミック展開・シム実行・`.bin` / `.cmd` ラッパー生成を一括検証する。

3. **`build` (`ubuntu-latest`)**
   - 6 ターゲットすべてに対して `CGO_ENABLED=0 GOOS=... GOARCH=... go build -trimpath -o ... ./cmd/n1` を実行し、クロスコンパイル破損を防止する。

4. **`installer-test`（マトリクス：`ubuntu-latest`, `macos-latest`, `windows-latest`）**
   - 現コミットから対象 OS/Arch のバイナリをビルドし、テスト用アーカイブ＋`SHA256SUMS.txt` を生成。
   - ローカル HTTP サーバー（モック配信元）を起動し、`N1_RELEASE_BASE_URL`・`N1_VERSION`・`N1_HOME`（一時ディレクトリ）・`N1_NO_MODIFY_PATH=1` を指定して `scripts/install.sh`（Unix）および `scripts/install.ps1`（Windows）を実行。
   - 以下を自動アサートする：
     - `$N1_HOME/bin/n1(.exe)` の配置と `n1 --version` の一致
     - `n1 setup` による `node` / `n1x` シム生成
     - チェックサム改ざん時にエラー終了すること（異常系検証）

---

## 4. CD（リリース）ワークフロー設計（`.github/workflows/release.yml`）

### 4.1 トリガー・権限
- **トリガー**: `push`（`tags: ['v*.*.*']`）
- **権限**:
  - ワークフロー既定: `contents: read`
  - リリース公開ジョブ: `contents: write`, `id-token: write`, `attestations: write`

### 4.2 ジョブパイプライン

```text
[1] verify (タグ形式検証 + go test -race)
        │
        ▼
[2] build (6ターゲット並列マトリクス: 静的ビルド + アーカイブ化 → artifact アップロード)
        │
        ▼
[3] release (ubuntu-latest)
      ├─ 全アーカイブ取得 → SHA256SUMS.txt 生成
      ├─ scripts/install.sh, scripts/install.ps1 を配布物へ同梱
      ├─ actions/attest-build-provenance で SLSA 来歴証明を付与
      └─ gh release create "${GITHUB_REF_NAME}" --generate-notes (+ ハイフン含みタグは --prerelease)
```

### 4.3 リリース品質・安全性ルール
- **タグとバージョンの厳格チェック**: `^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$` に一致しないタグは即失敗させる。
- **プレリリース自動判定**: タグに `-` を含む場合（例: `v0.1.0-rc.1`, `v0.1.0-beta.1`）は `--prerelease` を自動付与し、安定版の `/releases/latest` を汚染しない。
- **リトライ耐性**: ビルド完了前にリリースページを作成せず、全 6 ターゲット＋`SHA256SUMS.txt` が揃ってから一括作成する。

---

## 5. ワンライナーインストーラ設計（`scripts/install.sh` / `scripts/install.ps1`）

### 5.1 ユーザー向け導入コマンド（`uv` 方式）

```bash
# macOS / Linux / WSL2
curl -LsSf https://github.com/tako-dayo8/n1/releases/latest/download/install.sh | sh
```

```powershell
# Windows (PowerShell)
powershell -ExecutionPolicy ByPass -c "irm https://github.com/tako-dayo8/n1/releases/latest/download/install.ps1 | iex"
```

- **リリース資産として同梱公開する理由**:
  - `raw.githubusercontent.com/main/...` 参照と異なり、公開済みリリースとスクリプトの整合性が常に保証される。
  - 特定バージョン固定も `https://github.com/tako-dayo8/n1/releases/download/v0.1.0/install.sh` で自然に利用可能。

### 5.2 対応環境変数（Unix / Windows 共通）

| 環境変数 | デフォルト | 用途 |
| :--- | :--- | :--- |
| `N1_VERSION` | `latest` | インストールするバージョン（`latest`, `v0.1.0`, `0.1.0`） |
| `N1_HOME` | `~/.n1`（Windows: `%USERPROFILE%\.n1`） | インストール先ルート（バイナリは `<N1_HOME>/bin/`） |
| `N1_NO_MODIFY_PATH` | 未設定（`0`） | `1` / `true` 指定時、`n1 setup --no-modify-path` を実行してプロファイル変更を抑止 |
| `N1_RELEASE_BASE_URL` | `https://github.com/tako-dayo8/n1/releases` | 配布元ベース URL（CI モックテスト・企業ミラー切替用） |

### 5.3 処理フローと `n1 setup` への責務委譲

1. **OS / Arch 判定**
   - `install.sh`（POSIX `sh` 準拠、`set -eu`）:
     - `uname -s`: `Linux` → `linux`, `Darwin` → `darwin`
     - `uname -m`: `x86_64`/`amd64` → `amd64`, `aarch64`/`arm64` → `arm64`
     - macOS で Rosetta 2 下実行（`sysctl -n sysctl.proc_translated` が `1`）の場合はネイティブ `arm64` を優先選択。
   - `install.ps1`（PowerShell 5.1 / 7+ 互換）:
     - `[System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture`（フォールバックで `$env:PROCESSOR_ARCHITECTURE`）から `amd64` / `arm64` を判定。
2. **バージョン解決（GitHub API レート制限回避）**
   - `N1_VERSION` が `latest` の場合、`${N1_RELEASE_BASE_URL}/latest` の HTTP リダイレクト先 URL（`.../tag/vX.Y.Z`）からバージョンを取得する（GitHub REST API の未認証 60回/時制限を踏まない）。
   - 特定バージョン指定時は先頭 `v` の有無を正規化してタグ `v<ver>` と `<ver>` を確定する。
3. **安全なダウンロードと SHA-256 検証**
   - 一時ディレクトリを作成（Unix は `trap`、Windows は `try / finally` で必ず後始末）。
   - 対象アーカイブと `SHA256SUMS.txt` を取得（Unix は `curl` 優先・`wget` フォールバック）。
   - SHA-256 ハッシュを照合（Unix は `sha256sum` 優先・`shasum -a 256` フォールバック、Windows は `Get-FileHash -Algorithm SHA256`）。不一致時は即エラー終了。
4. **展開・アトミック配置**
   - `$N1_HOME/bin` を作成し、アーカイブを展開。
   - Unix は同一ディレクトリ配下の一時ファイル経由で `chmod +x` + `mv` によるアトミック置換。
   - Windows は既存 `n1.exe` 上書き時も安全に配置。
5. **`n1 setup` の実行委譲**
   - 配置した `"$N1_HOME/bin/n1"`（Windows: `n1.exe`）で `n1 setup`（`N1_NO_MODIFY_PATH=1` 時は `--no-modify-path` 付き）を実行。
   - これによりディレクトリ初期化、`node` / `n1x` シム生成、シェル PATH 追記、再読込案内のロジックを本体へ一元化する。

---

## 6. 補助設定・ドキュメント更新

### 6.1 Linter 設定（`.golangci.yml`）
- `golangci-lint` v2 形式または現行安定版に準拠し、過度な誤検知を避けつつ実用的な静的解析を有効化（例: `errcheck`, `govet`, `ineffassign`, `staticcheck`, `unused`, `misspell`, `gocritic` 等）。
- 既存コードベース全 12 パッケージで警告ゼロになることを確認の上で導入する。

### 6.2 依存更新自動化（`.github/dependabot.yml`）
- `gomod`（`/`）：週次チェック
- `github-actions`（`/`）：週次チェック

### 6.3 README 更新（`README.md` / `README_JA.md`）
- `Installation & Setup` セクションの先頭を **ワンライナーインストーラ（macOS/Linux/WSL2 & Windows PowerShell）** に刷新し、バージョン指定・PATH 変更抑止オプションを簡潔に記載する。
- GitHub Releases からの手動ダウンロードおよび既存の `go install`（開発者・Go 導入済みユーザー向け）を代替手段として残す。

---

## 7. 実装ファイル構成とマルチエージェント分割計画

実装時は `.agent/docs/coding-workflow.md` に基づき、以下のファイル境界で並列開発可能とする：

| 担当領域 | 対象ファイル |
| :--- | :--- |
| **Worker A: CI & 品質設定** | `.github/workflows/ci.yml`, `.golangci.yml`, `.github/dependabot.yml` |
| **Worker B: CD リリース** | `.github/workflows/release.yml` |
| **Worker C: インストーラ** | `scripts/install.sh`, `scripts/install.ps1` |
| **Worker D: ドキュメント** | `README.md`, `README_JA.md`（実装確定後または並列更新） |

---

## 8. 完了条件 (Definition of Done)

- [x] `.github/workflows/ci.yml`・`.github/workflows/release.yml`・`.github/dependabot.yml`・`.golangci.yml` の構文・スキーマが妥当である
- [x] ローカル環境で `go vet ./...`・`go test -count=1 ./...`・6 ターゲットクロスビルドがすべて成功する
- [x] `scripts/install.sh` が `shellcheck`（または利用可能な POSIX `sh -n` 構文チェック）を通過し、ローカルモック HTTP サーバーを使ったエンドツーエンド検証（正常インストール・SHA-256 不一致失敗・`N1_NO_MODIFY_PATH=1`・シム生成）を通過する
- [x] `scripts/install.ps1` の構文・ロジック・環境変数契約が設計仕様と完全一致している
- [x] `README.md` / `README_JA.md` のインストール手順が新しい配布方式と一致している
- [x] 初回プッシュ後、GitHub Actions 上で `ci.yml` の全ジョブ（Linux / macOS / Windows）がグリーンになる

---

## 9. Phase 2 以降の拡張候補（スコープ外・将来対応）

- **GHCR Docker イメージ公開**: `release.yml` から `ghcr.io/tako-dayo8/n1` へマルチアーキテクチャイメージ（`linux/amd64`, `linux/arm64`）を公開
- **Docker 実環境 E2E CI（`.github/workflows/e2e.yml`）**: `main` マージ時・夜間スケジュール・手動実行で既存 `Dockerfile` をビルドし、実 Node.js / npm レジストリ疎通を自動検証
- **パッケージマネージャ配布**:
  - Homebrew Tap（`tako-dayo8/homebrew-tap` への自動 Formula 更新）
  - Scoop Bucket（`tako-dayo8/scoop-bucket` への自動マニフェスト更新）
  - Winget（安定版リリース後にコミュニティリポジトリへ登録）
