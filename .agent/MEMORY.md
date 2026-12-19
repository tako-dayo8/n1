# MEMORY.md

このファイルは、エージェントが本プロジェクト（`n1`）に関して継続的に覚えておくべき情報・決定事項をまとめたメモリです。

## プロジェクト基本情報

- **プロジェクト名**: `n1`
- **ライセンス**: Mozilla Public License 2.0 (`MPL-2.0`)
- **ワークスペースパス**: `/home/kota/dev/n1`
- **Git リモート (`origin`)**: `git@github.com:tako-dayo8/n1.git`
- **デフォルトブランチ**: `main`
- **Git オブジェクトフォーマット**: `sha256`（リモートリポジトリが SHA-256 形式のため `--object-format=sha256` で初期化）

## エージェント運用メモ

- プロジェクトの記憶・タスク・ルール・ドキュメントはすべて `.agent/` 配下に Markdown 形式で保存する。
- 以下の構成を基本とし、作業のたびに参照・更新する：
  - `.agent/RULE.md`: 遵守すべきルール
  - `.agent/MEMORY.md`: 覚えておくべき情報・決定事項
  - `.agent/TASKS.md`: タスク管理
  - `.agent/docs/`: 設計・仕様・調査などの詳細ドキュメント
  - `.agent/rules/agent-context.md`: Antigravity が自動読み込みして `.agent/` 配下の参照を徹底するための常時ルール

## 技術選定・アーキテクチャ前提

- **実装言語**: Go（`go.mod`: `go 1.27.5`、モジュール: `github.com/tako-dayo8/n1`）
- **外部ライブラリ方針**: Cobra・TOML パーサ・SemVer 等、一般的な Go エコシステムを積極的に活用する
- **ロックファイル (`n1.lock`)**: TOML 形式。物理パス非依存の論理依存グラフを記録（`[root]` スナップショット＋ソート済み `[[packages]]`）
- **`node_modules` 配置**: `Resolver` / `Store` / `Linker` インターフェースで分離。Phase 1 は `HoistedLinker`（フラット＋衝突時ネスト、ハードリンク＋コピーフォールバック）とし、Phase 2 以降で Strict（pnpm 型）へ変更・選択式対応可能にする
- **MVP 互換ライン**: `.bin` 生成は MVP 対応、`optionalDependencies`（`os`/`cpu` フィルタ含む）・`peerDependencies`・ライフサイクルスクリプト・`pre/post` フックは Phase 2 以降
- **シム・実行構成**: 透過シムは `node`・`npm`・`npx`（アクティブ Node.js 同梱 `npm-cli.js`/`npx-cli.js` を実 `node` 経由で完全透過実行）。パッケージ即実行は独立コマンド `n1x`（`~/.n1/bin/n1x -> n1`、`uv`/`uvx` 方式、`n1 x` と実装共有）。`pnpm` / `yarn` / `corepack` シムは作成しない
- **Node 自動検出優先順位**: `.node-version` → `.nvmrc` → `package.json (engines.node)` → `~/.n1/default-version`（`n1 node use -g`）→ 未設定時は最新 LTS 自動取得
- **仕様書**: `.agent/docs/SPEC.md` に集約管理

## 開発環境メモ

- **`/tmp` 容量制限**: 本環境の `/tmp` tmpfs はクォータが小さいため、`go build` / `go test` 実行時は `GOTMPDIR` と `TMPDIR` を一時作業ディレクトリへ逃がすと安全。
- **CGO / `-race`**: 本環境には C コンパイラ（`gcc`/`clang`）が未導入で `CGO_ENABLED=0` のため、ローカルでの `go test -race` は実行不可（通常の `go test -count=1 -cover ./...` で検証し、`-race` は C コンパイラのある CI 環境等で実施する）。
- **依存モジュール**: `github.com/spf13/cobra v1.10.2`（Step 1）、`github.com/Masterminds/semver/v3 v3.5.0`（Step 2）、`github.com/pelletier/go-toml/v2 v2.4.3`・`golang.org/x/sync v0.25.0`（Step 4）。
- **バイナリ動作確認用 Docker サンドボックス**: ルートの `Dockerfile`（`golang:1.27-bookworm` → `debian:bookworm-slim` マルチステージ、非 root `tester`、`ca-certificates` + `libatomic1` 入り、バイナリのみ配置）から `docker build -t n1-test . && docker run --rm -it n1-test` で実機を汚さずに試せる（Node.js v26 系は `libatomic.so.1` を必要とするため `libatomic1` を同梱）。
- **SHA-256 Git リポジトリでの `/swarm` 隔離作業**: Antigravity の `swarm` ツール `workspace: "share"` は SHA-256 リポジトリを `VCS type Unknown` と判定して失敗するため、リポジトリ外（例: `/home/kota/dev/.n1-wt-<task>/<role>`）へ `git worktree add` で隔離 worktree を作成し、`workspace: "inherit"` で各コーダーへ割り当てる方式が確実。

## 決定事項ログ

| 日付 | 内容 | 理由・背景 |
| :--- | :--- | :--- |
| 2026-12-07 | Git リポジトリを初期化し、`origin` に `git@github.com:tako-dayo8/n1.git` を設定（`--object-format=sha256`, ブランチ `main`） | リモートリポジトリが SHA-256 かつデフォルトブランチ `main` だったため |
| 2026-12-07 | `.agent/` 配下に `RULE.md`, `MEMORY.md`, `TASKS.md`, `docs/`, `rules/` を整備 | セッションを跨いでルール・記憶・タスク・資料を継続管理するため |
| 2026-12-07 | コミットメッセージ形式を `<変更箇所>: <内容>`（例: `git: ignore lock file`, `cli: update ux`）に統一 | ユーザーからのルール指示 |
| 2026-12-07 | コーディング時のマルチエージェント開発体制を制定（規模別自動調整・事前設計・完全隔離コーダー・コーダー毎レビュアー・独立テスト徹底型テスター・統合ゲート・最大2〜3回差し戻し・難易度別モデル割当・ドキュメント自動同期） | `/grill-me` での要件すり合わせ結果（詳細は `.agent/docs/coding-workflow.md`） |
| 2026-12-07 | Antigravity 環境では `swarm` 優先でマルチエージェント体制を運用するルールを追記（`/swarm` 未起動時は案内または `invoke_subagent` へフォールバック） | ユーザーからの追加指示と Antigravity の `swarm` 起動制約を踏まえた運用設計 |
| 2026-12-07 | `n1` / `n1x` の Phase 1 (MVP) 仕様書を `.agent/docs/SPEC.md` に策定（Go + Cobra 等エコシステム、TOML `n1.lock`、`HoistedLinker`＋将来切替可能な `Linker` 分離、`.bin` のみ MVP 対応、`node` シム＋独立 `n1x`、Step 1〜5 マイルストーン） | ユーザーとの要件すり合わせ完了に基づく正式仕様化 |
| 2026-12-07 | Step 1（`cmd/n1`, `internal/config`, `internal/project`, `internal/cli`）を `/swarm` マルチエージェント体制で実装・レビュー・独立テスト・クロスコンパイル検証まで完了 | 仕様書 §7 Step 1 の完了条件 (DoD) を充足 |
| 2026-12-07 | `n1 setup` のシェル PATH 自動追記（`--no-modify-path` 抑止付き）、`n1 init [project-name]` のディレクトリ自動作成、およびバイナリ単体検証用 `Dockerfile`（`n1-test`）を追加 | ユーザー要望に基づく UX 強化と隔離サンドボックス検証環境整備 |
| 2026-12-07 | Step 2（`internal/toolchain` 全モジュール・`n1 use [-g]`・`n1 list`/`ls`・`Dockerfile` へ `libatomic1` 追加）を `/swarm` で実装・レビュー・独立テスト・実 Node.js (`v26.14.0`) Docker 疎通まで完了 | 仕様書 §7 Step 2 の完了条件 (DoD) を充足 |
| 2026-12-07 | `n1 list` を案B（`Installed:` / `Available:` セクション分割＋`--installed`/`--lts`/`--all`）へ拡張し、切替なし Node.js ダウンロードは役割分離のため `n1 node install <version>` とした（`n1 install` は Step 4 パッケージ依存インストール専念） | ユーザーとの仕様調整に基づくコマンド責務分離と UX 改善 |
| 2026-12-07 | Step 3（`internal/shim`、`cmd/n1/main.go` の `argv[0]` ディスパッチ、`n1 setup` での `node`/`n1x` シム生成、Unix `syscall.Exec` / Windows 子プロセス実行）を実装・レビュー・独立テスト・Docker 実 Node 透過切替確認まで完了 | 仕様書 §7 Step 3 の完了条件 (DoD) を充足 |
| 2026-12-08 | `nodejs.org/dist/index.json` のプレリリース（`v27.0.0-alpha.*`）を調査し、`n1 list`（デフォルト）および `ResolveVersion`（`latest`/部分指定）からプレリリースを除外（`--all` / 明示完全指定は対応）。あわせて Node.js ダウンロード時の進捗バー（TTY プログレスバー／非 TTY フェーズログ、`stderr` 出力）を追加 | ユーザーの確認・改善要望に基づく安全性・UX 強化 |
| 2026-12-08 | `n1 node install <version...>` の複数バージョン一括指定（例: `n1 node install 22 23 24 lts`、解決済み重複除外付き）に対応（未設定時の最新 LTS 自動フォールバックは現行仕様を維持） | ユーザーとの仕様確認・改善要望に基づく拡張 |
| 2026-12-08 | 作業着手前に `.agent/TASKS.md` の「進行中」へタスク・サブステップ・ブランチ/worktree・再開ポイントを記載し、フェーズの節目ごとに更新する中断・再開ルールを制定 | トークン上限や途中中断が起きても別セッションから安全に再開できるようにするため |
| 2026-12-08 | Step 4（`internal/{lockfile,registry,store,linker,resolver,pkgmgr}` および `n1 add` / `n1 install` / `n1 remove`）を `/swarm` 4波体制で実装・1対1レビュー・独立テスト・Docker 実 npm 疎通まで完了 | 仕様書 §7 Step 4 の完了条件 (DoD) を充足 |
| 2026-12-08 | Step 5（`internal/runner`、`n1 run`、`n1 x` / `n1x`、スタブ撤去、終了コード透過、全12パッケージテスト＆Docker フル MVP 実環境 E2E）を完了し、Phase 1 MVP 全マイルストーン達成 | 仕様書 §7 Step 5 の完了条件 (DoD) を充足 |
| 2026-12-08 | ルートの `README.md` を英語、`README_JA.md` を日本語として相互リンクし、ライセンスを Mozilla Public License 2.0 (`MPL-2.0`) に決定 | ユーザー指示に基づくドキュメントおよびライセンス方針の確定 |
| 2026-12-08 | CI/CD Phase 1 の実装方針を確定（純 GitHub Actions 案A・3 OS `-race` テスト・6 ターゲット GitHub Releases＋SLSA Provenance・`uv` 方式の `install.sh`/`install.ps1` 同梱公開・Dependabot）。設計書を `.agent/docs/CI_CD.md` に策定 | Go/Node 不要のワンライナー導入 UX 実現と、Git SHA-256 リポジトリ互換性の安全確保のため（GHCR / Docker E2E / Homebrew・Scoop は Phase 2 以降） |
| 2026-12-08 | CI/CD Phase 1（`.github/workflows/{ci,release}.yml`, `.golangci.yml`, `.github/dependabot.yml`, `scripts/install.{sh,ps1}`, `README{,_JA}.md`）を `/swarm` 並列実装・1対1レビュー・独立テスト・統合ゲートまで完了（Action バージョンは `checkout@v7` / `setup-go@v7` / `golangci-lint-action@v9` / `attest-build-provenance@v4` に統一） | Go/Node 不要のワンライナー導入と 3 OS 品質ゲート・6 ターゲット自動リリース基盤を整備するため |
| 2026-12-08 | GitHub Actions `ci.yml` 全ジョブグリーン化（`golangci-lint v2.15.0`、テストモック `-race` 解消、Windows `os.SameFile` & `DefaultPackageName` 対応）、`v0.1.0-rc.1` 実環境ワンライナーインストール疎通、および初回正式版 `v0.1.0` タグ公開まで完了（**CI/CD Phase 1 完了**） | 実リモート環境で CI・CD・配布インストーラの一気通貫動作を確認し、正式版配布（`/releases/latest/download/install.{sh,ps1}`）を有効化するため |
| 2026-12-08 | Phase 2 スコープを3機能に確定し `.agent/docs/SPEC_PHASE2.md` を策定、開発用ブランチ `feat/phase2` を作成：①自己アップデート（`n1 upgrade [version] [--check]`）、②グローバルパッケージ管理（`n1 add/remove/list -g`、`uv tool` 型パッケージ単位隔離 `~/.n1/global/packages/<encoded-pkg>/`＋`packages.toml`＋予約名保護）、③Node.js アンインストール（`n1 node uninstall <ver...>`、アクティブ/デフォルト保護＋`--force`） | ユーザーとの要件すり合わせ完了と `v0.1.0` 以降の機能ブランチ＋PR 運用（`CONTRIBUTING.md` 準拠）に基づく正式仕様化・ブランチ整備 |
| 2026-12-08 | OSS 外枠・コミュニティ基盤を整備（`CONTRIBUTING.md` / `CONTRIBUTING_JA.md` / `CODE_OF_CONDUCT.md` / `SECURITY.md` / `.github/ISSUE_TEMPLATE/{bug_report,feature_request,config}.yml` / `.github/PULL_REQUEST_TEMPLATE.md` / `.github/release.yml` / `.gitignore`）。あわせて `v0.1.0` 以降のブランチ→PR 運用方針、GitHub Private Vulnerability Reporting 窓口（個人メール非公開）、および AI 支援 PR の理解・検証・開示ポリシーを確定 | 次フェーズ実装前にプロジェクトのルール・協力の仕方・リリースノート分類・リポジトリ衛生を固めるため |
| 2026-12-10 | Node.js 管理コマンドを `n1 node <subcommand>`（`n1 node use`, `n1 node list`/`ls`, `n1 node install`/`i`）へ統一し、トップレベル `n1 list`/`ls` をプロジェクトのパッケージ一覧表示（直接依存＋`n1.lock` 解決済みバージョン）に変更。旧 `n1 use` は `stderr` 非推奨警告付きエイリアスとして移行期間中維持し、Phase 2 で完全廃止する方針を確定（ブランチ: `refactor/cli-node-namespace`） | Node ランタイム管理とパッケージ管理のコマンド責務を明確に分離し、Phase 2 の `n1 list -g` / `n1 node uninstall` と自然に整合させるため |
| 2026-12-10 | Node.js バージョン未設定時の最新 LTS フォールバック仕様を改善（ブランチ `feat/auto-default-lts`、`v0.2.1`）：`EnsureActive` の初回成功時に `~/.n1/default-version` へ自動保存し初回のみ `stderr` に案内（`n1 node use -g <version>` で変更可能）を出力、2回目以降は無音・オフライン即解決とする（`ResolveActive` は無副作用、書き込み失敗時は従来フォールバック継続） | 未設定環境でコマンド実行のたびに `stderr` 通知と `lts` 再解決が走るノイズとオーバーヘッドを解消するため |
| 2026-12-10 | Phase 2（ブランチ `feat/phase2`）の全機能（`internal/config` 拡張・`internal/selfupdate`・`internal/globalpkg`・`internal/toolchain/uninstall.go`・`internal/cli` 配線＆旧 `n1 use` 完全廃止・独立テスト＆実バイナリ自己置換統合テスト・ドキュメント同期・`n1-test` Docker 再ビルド＆実環境 E2E）を `/swarm` マルチエージェント体制で完了 | `.agent/docs/SPEC_PHASE2.md` の全完了条件および `.agent/RULE.md` 品質ゲートを充足 |
| 2026-12-11 | Go ツールチェーンを `1.27.4` → `1.27.5` へセキュリティ更新（`go.mod`・`Dockerfile`、ブランチ `hotfix/go-1.27.5-security`、`v0.2.2`） | `govulncheck` が検知した Go 1.27.4 標準ライブラリ脆弱性 4 件（`GO-2026-7052`, `GO-2026-7051`, `GO-2026-7049`, `GO-2026-7038`）を解消するため |
| 2026-12-14 | `v0.3.0-beta.1` 実機検証で判明した `tsx` / `esbuild` 未動作を受け、Phase 2 機能 4 **`optionalDependencies`（`os`/`cpu`/`libc` フィルタ）対応**の設計（`.agent/docs/SPEC_PHASE2.md` §6）を D1〜D6 すべて推奨案で確定（D1 全プラットフォーム分ロック記録＋インストール時ホストフィルタ、D2 `lockfile_version = 2`、D3 required 不一致エラー、D4 完全一致 optional は version manifest 取得、D5 `/bin/sh` `PT_INTERP`＋`N1_LIBC` 上書き、D6 `package.json` 未知キー全保持）。PR 通常 CI（`ci.yml`）はモック維持とし、マージ前実レジストリ E2E として `.github/workflows/e2e.yml`（Ready PR 自動実行＋`workflow_dispatch`、3 OS フル実機・Linux 生成 `n1.lock` の macOS/Windows `--frozen-lockfile` クロス互換・`musl` 選択検証）を追加する方針を確定（リリース順は実装後に決定） | 実プロジェクトのネイティブバイナリ配布系ツール（`esbuild` / `tsx` / `vite` / `rollup` / `biome` / `swc` / `lightningcss`）を安全・高速に動作させ、クロスプラットフォーム互換をマージ前に自動保証するため |
| 2026-12-14 | Phase 2 Wave 5（`optionalDependencies` `os`/`cpu`/`libc` フィルタ、`internal/platform`、`FetchVersionMeta`、`n1.lock` v2、`package.json` 未知キー保持、`.github/workflows/e2e.yml`）を `/swarm` マルチエージェント体制で完了し、全 15 内部パッケージテスト・`govulncheck` 0件・6 ターゲットビルド・`n1-test` Docker 再ビルド＆実機 E2E（`tsx`/`vite`/`@biomejs/biome`/`N1_LIBC=musl rollup`/`add -g tsx`/`n1x tsx`/v1→v2移行）すべて通過 | `.agent/docs/SPEC_PHASE2.md` §6 の全完了条件および `.agent/RULE.md` 品質ゲートを充足 |
| 2026-12-16 | Phase 3（ブランチ `feat/phase3`、`feat/phase2` から分岐）のスコープを `/grill-me` で確定し、詳細設計仕様書 `.agent/docs/SPEC_PHASE3.md` を策定（2026-12-17 レビュー反映済み）：①Node 同梱 `npm`/`npx` 透過シム（デフォルト生成・完全透過・予約名保護追加）、②`peerDependencies` 自動解決（pnpm/Bun 方式・既存不一致は警告続行・ルート自身の非 optional peer も対象・`n1.lock` v3 自動移行）、③依存管理コマンド（`n1 update` [`up` エイリアスなし・`--latest`・`-g`]、`n1 outdated` [終了コード 0・`-g`・`--json`]、`n1 audit` [`--audit-level`・`--fix`（安全なレンジ内修正）・`--force`（直接依存メジャー更新）・`--dry-run`・`--json`]）、④キャッシュ＆診断（`n1 cache dir/status/clean [--dry-run]`、`n1 doctor [--fix] [--online] [--json]`）。`postinstall`・`pnpm`/`yarn` シム・`overrides` は Phase 4 以降送り | ユーザーとの要件すり合わせおよび仕様書レビューに基づく Phase 3 正式仕様化 |
| 2026-12-17 | Phase 3 全機能（Wave 1〜4・ブランチ `feat/phase3`）を `/swarm` マルチエージェント体制で実装・1対1レビュー・独立テスト（全 18 内部パッケージ PASS）・6 ターゲットビルド・`docker build -t n1-test .` 再ビルド＆Docker 実機 E2E（`npm`/`npx` シム、`react-dom`→`react` peer 自動解決・v3 ロック、`update`/`outdated`/`audit`/`cache`/`doctor --online`/グローバル更新）まで完了 | `.agent/docs/SPEC_PHASE3.md` の全完了条件および `.agent/RULE.md` 品質ゲートを充足 |
