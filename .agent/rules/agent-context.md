---
trigger: always_on
description: Always load and maintain .agent/ documentation (RULE.md, MEMORY.md, TASKS.md, docs/)
---

# `.agent/` コンテキスト参照ルール

このリポジトリで作業する際は、以下を常に徹底すること：

1. セッション開始時およびタスク着手時に、`.agent/RULE.md`、`.agent/MEMORY.md`、`.agent/TASKS.md` を確認し、作業内容に関連する `.agent/docs/` 配下のドキュメントを都度読み込むこと。`.agent/TASKS.md` の「進行中 (In Progress)」に未完タスクが残っている場合は、作業状態（`git status` / `git worktree list` 等）を確認した上でそこから再開すること。
2. **作業着手前の進行中登録（中断・再開対策）**: 実装やファイル編集を始める前に、必ず `.agent/TASKS.md` の「進行中 (In Progress)」へ今から着手するタスク・サブステップ・対象範囲・作業ブランチ/worktree を記載してから作業を開始し、フェーズの節目ごと（事前設計完了・Wave 統合・テスト完了など）にチェックポイントを更新すること。
3. 新しいルール、覚えておくべき前提・決定事項、タスクの追加や完了、設計・仕様の変更が発生した場合は、対応する `.agent/` 配下の Markdown ファイルを必ず最新状態に更新すること。
