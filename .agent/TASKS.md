# TASKS.md

このファイルは、本プロジェクト（`n1`）のタスク一覧と進捗を管理します。

## 進行中 (In Progress)

- （現在なし）

## 未着手 (Todo)

- [ ] Step 4: パッケージ管理コア（Registry / Resolver / TOML `n1.lock` / Store / `HoistedLinker` / `.bin` 生成 / `n1 add`, `install`, `remove`）
- [ ] Step 5: Task Runner & `n1x`（`n1 run`, `n1x` / `n1 x`）および全体 E2E テスト・クロスコンパイル検証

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
