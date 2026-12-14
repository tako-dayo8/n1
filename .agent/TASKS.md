# TASKS.md

このファイルは、本プロジェクト（`n1`）のタスク一覧と進捗を管理します。

## 進行中 (In Progress)

<!--
着手前ルール: 実装・編集を始める前に必ずここへ対象タスクを記載し、フェーズ進行ごとに更新すること。
記載テンプレート:
- [ ] **<タスク名>**（フェーズ: <現在地> / ブランチ・worktree: <あれば記載>）
  - [x] 完了済みサブステップ
  - [ ] 現在のサブステップ
  - 再開ポイント: <中断時に次に行うべき具体的な1手>
-->

- [ ] **Phase 2 追加仕様: `optionalDependencies`（`os`/`cpu`/`libc` フィルタ）＋マージ前実レジストリ E2E**（フェーズ: Wave 5a 実装開始 / ブランチ: `feat/phase2` / worktree: `/home/kota/dev/.n1-wt-wave5/{platform,regproj,reslock}`）
  - [x] 事前調査（実 npm レジストリで `esbuild` / `@esbuild/linux-x64` / `@rollup/rollup-linux-x64-{gnu,musl}` のメタデータ検証、`n1` の `store` が実行ビットを保持することを確認）
  - [x] `.agent/docs/SPEC_PHASE2.md` §6・Wave 5 策定、D1〜D6 すべて推奨案で確定（PR CI モック維持、リリース順は実装後に決定）＆仕様書コミット・プッシュ（`43c473f`）
  - [x] マージ前実レジストリ E2E テスト方式確定（`.github/workflows/e2e.yml`: Ready PR 自動実行＋`workflow_dispatch`、3 OS フル実機＋Linux 生成 `n1.lock` の macOS/Windows `--frozen-lockfile` クロス互換検証）
  - [ ] Wave 5a: コア並列実装（`platform`, `registry`+`project`, `resolver`+`lockfile`）＋1対1レビュー
  - [ ] Wave 5b: 統合実装（`pkgmgr`, `runner`, `globalpkg`, `cli`）＋1対1レビュー
  - [ ] Wave 5c: 独立テスト作成・実行（全パッケージ）＋`.github/workflows/e2e.yml`＆ドキュメント同期
  - [ ] Wave 5d: 統合ゲート（`go vet` / `govulncheck` / 全 `go test` / 6 ターゲットビルド / `docker build -t n1-test .` 再ビルド＆実機 E2E）
  - 再開ポイント: Wave 5a（`platform`, `regproj`, `reslock`）のレビュー通過・`feat/phase2` 統合後、Wave 5b へ進む

## 未着手 (Todo)

- [ ] **CI/CD Phase 2（将来拡張候補）**: GHCR Docker イメージ公開、Docker 実環境 E2E ワークフロー（`e2e.yml`）、Homebrew Tap / Scoop / Winget 配布
- [ ] **本体 Phase 3（将来拡張候補）**: `StrictLinker` (pnpm 型)、Workspaces、`.npmrc` 認証、`peerDependencies` 自動解決、ライフサイクルスクリプト明示実行など（`optionalDependencies` の `os`/`cpu`/`libc` フィルタは Phase 2 追加仕様として `SPEC_PHASE2.md` §6 で設計済み）

## 完了 (Done)

- [x] `git init --object-format=sha256 -b main` の実行およびリモート `origin` (`git@github.com:tako-dayo8/n1.git`) の設定 (2026-12-07)
- [x] `.agent/` 配下の初期構成（`RULE.md`, `MEMORY.md`, `TASKS.md`, `docs/`, `rules/`）の作成 (2026-12-07)
- [x] 初期構成の初回コミットおよび `origin/main` へのプッシュ (2026-12-07)
- [x] コミットメッセージ規約のルール化およびプッシュ (2026-12-07)
- [x] コーディング時のマルチエージェント開発体制ルール策定および `.agent/docs/coding-workflow.md` 作成 (2026-12-07)
- [x] Phase 1 (MVP) 要件定義・設計仕様書 `.agent/docs/SPEC.md` の策定 (2026-12-07)
- [x] Step 1: CLI 骨格・`N1_HOME` 設定・ディレクトリ初期化・`n1 init` の実装および独立テスト・統合ゲート通過 (2026-12-07)
- [x] Step 2: Node.js Toolchain 管理（index キャッシュ・SemVer/LTS 解決・優先順位自動検出・SHA-256 検証・安全展開・`n1 use` / `n1 list`）の実装および統合ゲート・実 Node.js Docker 疎通通過 (2026-12-07)
- [x] 仕様拡張: `n1 list` 案B（`Installed:` / `Available:` セクション分割＋`--installed`/`--lts`/`--all`）および `n1 node install <version>` の実装・コミット (2026-12-07)
- [x] Step 3: 透過シム基盤（`n1 setup` での `node` / `n1x` シム生成、`argv[0]` ディスパッチ、Unix `syscall.Exec` / Windows 子プロセス実行、独立テスト・Docker 実 Node 透過切替確認）の実装 (2026-12-07)
- [x] UX・品質改善: `index.json` プレリリース調査とデフォルト除外、Node.js ダウンロード進捗バー（TTY/非TTY `stderr` 出力）、`n1 node install <version...>` 複数バージョン指定対応 (2026-12-08)
- [x] エージェントワークフロー改善: 作業着手前の `.agent/TASKS.md` 進行中登録＆チェックポイント更新ルール（中断・再開対策）を整備 (2026-12-08)
- [x] Step 4: パッケージ管理コア（`lockfile` / `registry` / `store` / `linker` / `resolver` / `pkgmgr` / `n1 add`, `install`, `remove`）の実装・独立テスト・統合ゲート・Docker 実 npm レジストリ疎通完了 (2026-12-08)
- [x] Step 5: Task Runner & `n1x`（`internal/runner`、`n1 run`、`n1 x` / `n1x`、スタブ撤去、全12パッケージ統合ゲート、Docker フル MVP 実環境 E2E 完了 — **Phase 1 MVP 全工程完了**） (2026-12-08)
- [x] ドキュメント・ライセンス整備: 英語版 `README.md`・日本語版 `README_JA.md`（相互リンク付き）および `LICENSE`（Mozilla Public License 2.0）の作成・レビュー反映・コミット＆プッシュ (2026-12-08)
- [x] CI/CD Phase 1 設計仕様書（`.agent/docs/CI_CD.md`）策定およびタスク・メモリ整理 (2026-12-08)
- [x] CI/CD Phase 1 実装（`.github/workflows/ci.yml`, `.github/workflows/release.yml`, `.golangci.yml`, `.github/dependabot.yml`, `scripts/install.sh`, `scripts/install.ps1`, `README.md`, `README_JA.md`）を `/swarm` 並列実装・1対1レビュー・独立テスト・統合ゲートまで完了 (2026-12-08)
- [x] 初回 CI 失敗修正（`golangci-lint` `v2.15.0` 化・`.golangci.yml` 調整・`linker` `slices.Concat` & `os.SameFile` Windows 対応・テストモック `httptest.NewUnstartedServer` `-race` 修正・Windows `installer-test` の `$LASTEXITCODE` リセット）を実装・Docker ローカル検証通過 (2026-12-08)
- [x] Windows `DefaultPackageName` 修正（`internal/project/project.go`: `.` / `..` 以外のパスで Windows `GetFullPathNameW` による末尾ドット自動除去を回避） (2026-12-08)
- [x] GitHub Actions `ci.yml` 初回全ジョブ（`Lint & Security`・3 OS `-race` `Test`・6 ターゲット `Cross-Compile`・3 OS `Installer Test`）グリーン確認完了 (2026-12-08)
- [x] GitHub Actions `release.yml` 初回稼働確認（`v0.1.0-rc.1` プレリリース公開・実環境ワンライナーインストール疎通確認、および初回正式リリース `v0.1.0` タグ公開完了 — **CI/CD Phase 1 全工程完了**） (2026-12-08)
- [x] プロジェクト外枠・OSS 運用基盤整備（`CONTRIBUTING.md`, `CONTRIBUTING_JA.md`, `CODE_OF_CONDUCT.md`, `SECURITY.md`, `.github/ISSUE_TEMPLATE/*`, `.github/PULL_REQUEST_TEMPLATE.md`, `.github/release.yml`, `.gitignore` 作成、および `README{,_JA}.md`・`.agent/{RULE,MEMORY}.md` 同期・検証完了） (2026-12-08)
- [x] CLI コマンド整理（ブランチ `refactor/cli-node-namespace`: Node.js 管理を `n1 node use` / `n1 node list` / `n1 node install` に統一、旧 `n1 use` を Phase 2 廃止予定の非推奨エイリアス化、トップレベル `n1 list`/`ls` をプロジェクト直接依存パッケージ一覧に変更、仕様書・README・テスト・6 ターゲットビルド検証完了） (2026-12-10)
- [x] 最新 LTS フォールバック時の自動グローバルデフォルト設定パッチ（ブランチ `feat/auto-default-lts` / `v0.2.1`: `EnsureActive` の初回 `SourceLatestLTS` フォールバック成功時に `~/.n1/default-version` へ自動保存＋初回のみ `stderr` 案内出力、2回目以降はオフライン無音解決、テスト・ドキュメント・Docker 実機確認完了） (2026-12-10)
- [x] Phase 2 機能実装（ブランチ `feat/phase2`: `n1 upgrade [version] [--check]` 自己アップデート、`n1 add/remove/list -g` 隔離型グローバルパッケージ管理、`n1 node uninstall` オフライン削除＋アクティブ/デフォルト保護＋`--force`、旧トップレベル `n1 use` 完全廃止、実バイナリ自己置換統合テスト含む全14内部パッケージテスト・6ターゲットビルド・`docker build -t n1-test .` 再ビルド＆Docker 実環境 E2E 通過） (2026-12-10)
- [x] Hotfix: Go `1.27.5` セキュリティ更新（ブランチ `hotfix/go-1.27.5-security` / `v0.2.2`: `go.mod` / `Dockerfile` を `go 1.27.5` へ引き上げ、`govulncheck` で検知された Go 1.27.4 標準ライブラリ脆弱性 4 件 `GO-2026-7052` / `GO-2026-7051` / `GO-2026-7049` / `GO-2026-7038` を解消） (2026-12-11)
