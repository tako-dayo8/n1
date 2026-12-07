# TASKS.md

このファイルは、本プロジェクト（`n1`）のタスク一覧と進捗を管理します。

## 進行中 (In Progress)

- （現在なし）

## 未着手 (Todo)

- [ ] Step 1: CLI 骨格・`N1_HOME` 設定・ディレクトリ初期化・`n1 init` の実装（`cmd/n1`, `internal/config`, `internal/cli`, `internal/project`）
- [ ] Step 2: Node.js Toolchain 管理（index 取得・SHA-256 検証・展開・優先順位自動検出・`n1 use` / `n1 list`）
- [ ] Step 3: 透過シム基盤（`n1 setup` での `node` / `n1x` 配置、`argv[0]` ディスパッチ、プロセス置換）
- [ ] Step 4: パッケージ管理コア（Registry / Resolver / TOML `n1.lock` / Store / `HoistedLinker` / `.bin` 生成 / `n1 add`, `install`, `remove`）
- [ ] Step 5: Task Runner & `n1x`（`n1 run`, `n1x` / `n1 x`）および全体 E2E テスト・クロスコンパイル検証

## 完了 (Done)

- [x] `git init --object-format=sha256 -b main` の実行およびリモート `origin` (`git@github.com:tako-dayo8/n1.git`) の設定 (2026-12-07)
- [x] `.agent/` 配下の初期構成（`RULE.md`, `MEMORY.md`, `TASKS.md`, `docs/`, `rules/`）の作成 (2026-12-07)
- [x] 初期構成の初回コミットおよび `origin/main` へのプッシュ (2026-12-07)
- [x] コミットメッセージ規約のルール化およびプッシュ (2026-12-07)
- [x] コーディング時のマルチエージェント開発体制ルール策定および `.agent/docs/coding-workflow.md` 作成 (2026-12-07)
- [x] Phase 1 (MVP) 要件定義・設計仕様書 `.agent/docs/SPEC.md` の策定 (2026-12-07)
