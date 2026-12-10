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

- [ ] **Phase 2 機能実装（自己アップデート・グローバルパッケージ管理・Node.js アンインストール・旧 `n1 use` 廃止）**（フェーズ: 事前設計完了・実装着手待ち / ブランチ: `feat/phase2`）
  - [x] 要件すり合わせ完了（`n1 upgrade`・`uv tool` 型隔離グローバルパッケージ・`n1 node uninstall` アクティブ/デフォルト保護＋`--force`・旧 `n1 use` 完全廃止）
  - [x] Phase 2 設計仕様書（`.agent/docs/SPEC_PHASE2.md`）策定＆`.agent/` ドキュメント同期
  - [x] 機能開発用ブランチ `feat/phase2` 作成・`main`（PR #4 CLI 整理）マージ・設計書整合済み
  - [ ] Wave 0/1: 基盤拡張（`internal/config`）＋ 3 機能並列実装（`internal/selfupdate`, `internal/globalpkg`, `internal/toolchain`）＋ 1対1 レビュー
  - [ ] Wave 2: CLI 統合（`internal/cli`: `upgrade`, `add -g`, `remove -g`, `list -g`, `node uninstall`, 旧 `n1 use` 削除）＋ レビュー
  - [ ] Wave 3: 独立テスト作成・実行（各パッケージ＋CLI 結合テスト＋実バイナリ自己置換統合テスト）
  - [ ] 統合ゲート（`go vet` / `go test -count=1 -cover ./...` / 6 ターゲットクロスビルド / `docker build -t n1-test .` 再ビルド＆実環境疎通）＋ README / SPEC 同期 → `main` 向け PR 作成
  - 再開ポイント: `feat/phase2` ブランチ上で `.agent/docs/SPEC_PHASE2.md` に従い Wave 0 (`internal/config`) → Wave 1（各隔離 worktree は `feat/phase2` 起点で作成し `feat/phase2` へ統合）へ着手する

## 未着手 (Todo)

- [ ] **CI/CD Phase 2（将来拡張候補）**: GHCR Docker イメージ公開、Docker 実環境 E2E ワークフロー（`e2e.yml`）、Homebrew Tap / Scoop / Winget 配布
- [ ] **本体 Phase 2（将来拡張候補）**: `optionalDependencies` OS/CPU フィルタ、`StrictLinker` (pnpm 型)、Workspaces、`.npmrc` 認証、ライフサイクルスクリプト明示実行など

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
