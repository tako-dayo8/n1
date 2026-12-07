# MEMORY.md

このファイルは、エージェントが本プロジェクト（`n1`）に関して継続的に覚えておくべき情報・決定事項をまとめたメモリです。

## プロジェクト基本情報

- **プロジェクト名**: `n1`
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

## 決定事項ログ

| 日付 | 内容 | 理由・背景 |
| :--- | :--- | :--- |
| 2026-12-07 | Git リポジトリを初期化し、`origin` に `git@github.com:tako-dayo8/n1.git` を設定（`--object-format=sha256`, ブランチ `main`） | リモートリポジトリが SHA-256 かつデフォルトブランチ `main` だったため |
| 2026-12-07 | `.agent/` 配下に `RULE.md`, `MEMORY.md`, `TASKS.md`, `docs/`, `rules/` を整備 | セッションを跨いでルール・記憶・タスク・資料を継続管理するため |
| 2026-12-07 | コミットメッセージ形式を `<変更箇所>: <内容>`（例: `git: ignore lock file`, `cli: update ux`）に統一 | ユーザーからのルール指示 |
