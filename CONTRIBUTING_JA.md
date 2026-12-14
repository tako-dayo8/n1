# n1 へのコントリビューションガイド

[English](./CONTRIBUTING.md) | [日本語](./CONTRIBUTING_JA.md)

**n1** へのコントリビューションにご関心をお寄せいただきありがとうございます！バグ報告、機能提案、ドキュメント改善、コード修正など、あらゆる形でのご協力を歓迎します。

> **言語について**: ドキュメント・コードコメント・コミットメッセージは英語を基本としていますが、Issue・Pull Request・議論は **日本語でも大歓迎** です。書きやすい言語でお気軽にご参加ください。

---

## 行動規範（Code of Conduct）

本プロジェクトは [Contributor Covenant 行動規範](./CODE_OF_CONDUCT.md) に準拠しています。すべての参加者は、互いを尊重し、安心して議論・協力できるコミュニティづくりにご協力ください。

---

## コントリビューションの方法

- **バグ報告**: OS・アーキテクチャ・`n1 --version`・再現手順を添えて [Bug Report](https://github.com/tako-dayo8/n1/issues/new?template=bug_report.yml) を起票してください。
- **機能提案・改善案**: ユースケースや背景を添えて [Feature Request](https://github.com/tako-dayo8/n1/issues/new?template=feature_request.yml) を起票してください。
- **ドキュメント改善**: 誤字修正、説明の補足、[README.md](./README.md) / [README_JA.md](./README_JA.md) の更新など。
- **コードの提出**: Pull Request でバグ修正や機能追加を提出してください。大きな機能追加、アーキテクチャ変更、破壊的変更を伴う場合は、実装に着手する前にまず Issue で設計方針を相談していただくとスムーズです。
- **セキュリティ脆弱性の報告**: 公開 Issue には**記載せず**、[SECURITY.md](./SECURITY.md) の手順に従って非公開でご報告ください。

---

## 開発環境のセットアップ

### 前提ツール

- **Git 2.29 以上**: このリポジトリは SHA-256 Git オブジェクト形式（`--object-format=sha256`）を使用しています。
- **Go 1.27 以上**: [`go.mod`](./go.mod) に記載のバージョンに合わせてください。
- **任意ツール**（CI で実行しているチェックをローカルでも回す場合）:
  - [`golangci-lint`](https://golangci-lint.run/)（CI では `v2.15.0`、設定は [`.golangci.yml`](./.golangci.yml)）
  - [`shellcheck`](https://www.shellcheck.net/)（`scripts/install.sh` を変更する場合）
  - **Docker**（任意。ルートの [`Dockerfile`](./Dockerfile) を使ってホスト環境を汚さず動作確認できます）

### ローカルでのビルドとテスト

```bash
# GitHub 上で https://github.com/tako-dayo8/n1 を Fork してからクローン
git clone https://github.com/<your-username>/n1.git
cd n1
git remote add upstream https://github.com/tako-dayo8/n1.git

# バイナリのビルド
go build -o n1 ./cmd/n1

# レースディテクタ付きテストの実行
go test -race -count=1 -cover ./...
```

> **補足**: ローカル環境に C コンパイラが無い場合（`CGO_ENABLED=0`）は `go test -count=1 -cover ./...` を実行してください。CI 上では Linux / macOS / Windows すべてで `-race` 付きテストが実行されます。

隔離された Linux コンテナ内でバイナリを実機検証したい場合：

```bash
docker build -t n1-test .
docker run --rm -it n1-test
```

---

## プロジェクト構成

```text
cmd/n1/             # エントリポイントと argv[0] シム振り分け（n1, n1x, node）
internal/
├── cli/            # Cobra コマンド定義・フラグ・出力 UX
├── config/         # N1_HOME 構成・環境変数・シェル PATH 設定
├── platform/       # ホスト OS/CPU/libc 検出（N1_LIBC 上書き含む）と npm プラットフォーム適合判定
├── project/        # package.json 読み書き・プロジェクトルート検出
├── toolchain/      # Node.js index キャッシュ・SemVer/LTS 解決・SHA-256 検証・展開・削除
├── shim/           # 透過 node シム（Unix は syscall.Exec、Windows は子プロセス実行）
├── registry/       # npm abbreviated metadata（ETag キャッシュ）・tarball 取得＆SRI 検証
├── lockfile/       # 決定的 TOML 形式 n1.lock の読み書き
├── store/          # コンテンツ指向グローバルパッケージストア（~/.n1/cache/store）
├── linker/         # node_modules 展開（Linker インターフェース、現在は HoistedLinker）
├── resolver/       # 依存グラフ解決
├── pkgmgr/         # add / install / remove の統合オーケストレーション
├── globalpkg/      # 隔離グローバルパッケージ管理（~/.n1/global/packages, packages.toml）
├── selfupdate/     # GitHub Releases 経由の自己アップデート（SHA-256 検証・シム再同期）
└── runner/         # n1 run スクリプト実行および n1x / n1 x 一時実行
scripts/            # ワンライナーインストーラ（install.sh, install.ps1）
```

---

## ブランチ運用と Pull Request の流れ

`v0.1.0` 以降、機能開発およびバグ修正は Fork → ブランチ → Pull Request 経由で進めます：

1. **本家 `main` と同期し、自分の Fork 上に作業ブランチを作成**:
   ```bash
   git fetch upstream
   git checkout -b feat/short-description upstream/main   # または fix/..., docs/..., refactor/...
   ```
   *（書き込み権限のあるメンテナーは `origin/main` から直接ブランチを作成できます。）*
2. **目的を絞った変更**を行い、対応する単体・結合テストを追加／更新します。
3. ユーザー向け挙動が変わる場合は **ドキュメント**（`README.md` / `README_JA.md` 等）もあわせて更新します。
4. [`.github/workflows/ci.yml`](./.github/workflows/ci.yml) に準じた **ローカル検証**（下記参照）を実行します。
5. **自分の Fork へ push し、`tako-dayo8/n1` の `main` 向け Pull Request を作成**（PR テンプレートに沿って記入）:
   ```bash
   git push -u origin feat/short-description
   ```
6. **CI 通過とレビュー完了後にマージ**: [`.github/workflows/ci.yml`](./.github/workflows/ci.yml)（Lint & Security、3 OS `-race` テスト、6 ターゲットクロスコンパイル、3 OS インストーラテスト）に加え、Draft でない PR で実行される実レジストリ 3 OS E2E ワークフロー（[`.github/workflows/e2e.yml`](./.github/workflows/e2e.yml)）のすべてが通ることを確認します（初回コントリビュータの PR では、メンテナーの承認後に CI が実行されます）。

> メンテナーによる軽微なドキュメント修正や保守作業は柔軟に対応する場合がありますが、機能実装や挙動変更は PR と CI を通してマージします。

---

## コミットメッセージ規約

`n1` では **`<変更箇所>: <内容>`** 形式を採用しています（Conventional Commits の `feat:` や `chore:` ではなく、対象コンポーネント・領域名をプレフィックスにします）：

```text
<scope>: <簡潔な変更内容>
```

**例:**

- `cli: add --json output to n1 list`
- `linker: handle hardlink fallback on cross-device mounts`
- `toolchain: ignore prerelease versions by default`
- `installer: verify sha256 checksum on macos`
- `docs: document N1_REGISTRY environment variable`
- `ci: update golangci-lint to v2.15.0`
- `deps: bump cobra to v1.10.2`

**よく使うスコープ**: `cli`, `config`, `platform`, `project`, `toolchain`, `shim`, `registry`, `lockfile`, `store`, `linker`, `resolver`, `pkgmgr`, `globalpkg`, `selfupdate`, `runner`, `installer`, `ci`, `docs`, `deps`, `git`

---

## PR 前の検証チェックリスト（CI 準拠）

PR の作成・更新前に、変更内容に関係するチェックを手元で実行してください：

```bash
# 静的解析・Lint
go vet ./...
golangci-lint run

# テスト実行（対応環境では -race 付き）
go test -race -count=1 -cover ./...

# 脆弱性チェックと go.mod / go.sum の整合確認
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
go mod tidy && git diff --exit-code go.mod go.sum

# scripts/install.sh を編集した場合
sh -n scripts/install.sh && shellcheck scripts/install.sh
```

パス処理、シンボリックリンク／ハードリンク、プロセス実行、シェル設定など OS 依存箇所を変更した場合は、クロスコンパイル確認も推奨します：

```bash
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build ./cmd/n1
CGO_ENABLED=0 GOOS=darwin  GOARCH=arm64 go build ./cmd/n1
```

---

## AI 支援コントリビューションに関する方針

`n1` では、AI コーディングツール（LLM・コーディングエージェント・補完ツール等）を活用したコントリビューションを **歓迎** しています。ただし、以下のルールを守ってください：

1. **内容の理解と責任**: PR に含まれるすべてのコードに対する責任は提出者にあります。AI が生成したコードは必ず自身で精査し、設計意図の説明やレビュー指摘への対応ができる状態で提出してください。
2. **実動作確認とテスト**: テスト・Lint を手元で通し、実際に動作を確認してください。未確認のまま丸投げされた PR はレビューせずにクローズする場合があります。
3. **利用の透明な開示**: PR 説明欄のチェック項目・記述欄にて、AI ツールを利用したかどうか、および利用範囲（例: テスト草案作成、リファクタリング、実装補助など）を簡潔に記載してください。
4. **ライセンス遵守**: [MPL-2.0](./LICENSE) と両立しない第三者コードが混入しないようご注意ください。

---

## ライセンス

`n1` へのコントリビューションは、すべて [Mozilla Public License 2.0](./LICENSE)（`MPL-2.0`）の下で公開されることに同意したものとみなされます。
