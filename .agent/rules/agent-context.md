---
trigger: always_on
description: Always load and maintain .agent/ documentation (RULE.md, MEMORY.md, TASKS.md, docs/)
---

# `.agent/` コンテキスト参照ルール

このリポジトリで作業する際は、以下を常に徹底すること：

1. セッション開始時およびタスク着手時に、`.agent/RULE.md`、`.agent/MEMORY.md`、`.agent/TASKS.md` を確認し、作業内容に関連する `.agent/docs/` 配下のドキュメントを都度読み込むこと。
2. 新しいルール、覚えておくべき前提・決定事項、タスクの追加や完了、設計・仕様の変更が発生した場合は、対応する `.agent/` 配下の Markdown ファイルを必ず最新状態に更新すること。
