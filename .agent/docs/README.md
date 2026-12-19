# docs/

このディレクトリは、本プロジェクト（`n1`）に関する詳細ドキュメント（設計書、仕様書、調査メモ、ADR、手順書など）を Markdown 形式で保管する場所です。

## ドキュメント一覧

| ファイル | 概要 |
| :--- | :--- |
| [CI_CD.md](./CI_CD.md) | CI/CD・GitHub Releases・ワンライナーインストーラ（`install.sh` / `install.ps1`）の設計仕様書（Phase 1＋Phase 2 拡張候補） |
| [coding-workflow.md](./coding-workflow.md) | コーディング時のマルチエージェント開発体制（コーダー・レビュアー・テスター・マネージャー）の詳細プロトコル |
| [SPEC.md](./SPEC.md) | `n1` / `n1x` の Phase 1 (MVP) 要件定義・データ構造・アーキテクチャ・実装マイルストーン仕様書 |
| [SPEC_PHASE2.md](./SPEC_PHASE2.md) | Phase 2（`n1 upgrade`・グローバルパッケージ管理 `add/remove/list -g`・`n1 node uninstall`・**`optionalDependencies` 対応（`os`/`cpu`/`libc` フィルタ、`n1.lock` v2）**）の設計・要件仕様書 |
| [SPEC_PHASE3.md](./SPEC_PHASE3.md) | Phase 3（`npm`/`npx` 透過シム・`peerDependencies` 自動解決＆`n1.lock` v3・依存管理 `update`/`outdated`/`audit`・キャッシュ＆診断 `cache`/`doctor`）の設計・要件仕様書 |

## 運用ガイド

- 新しいドキュメントを追加したら、この `README.md` の「ドキュメント一覧」に追記すること。
- 関連する作業を行う際は、該当ドキュメントを事前に読み込み、実装と乖離が出た場合は速やかに更新すること。
