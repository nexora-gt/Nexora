# Nexora 実装計画

## Context

Nexora は、個人でも運用できる軽量な連合型 Git Forge である。中央管理サーバーに依存せず、各インスタンスが独立してユーザー・リポジトリを管理し、NP/1 プロトコルを通じて Issue や Pull Request を連携させる。

決定事項:

- **ソース正本**: `D:\Nexora-Public`。実装・仕様・計画書・テストはすべてここに置く。`D:\Nexora` はローカル実行データ（`var/`）やデプロイ・運用手順など非公開作業に使う。
- **フロントエンド**: React + Vite + TypeScript。
- **ライセンス**: AGPL-3.0-or-later。
- **技術構成**: Go 1.27、PostgreSQL 18、Git CLI、Ed25519、DB ベース Outbox。
- **環境**: Go 1.27.4、Node 24.20.0 / npm 11.19.0、Git 2.55.0、PostgreSQL 18.6。Docker と make は使わない。

最重要の原則は **Federation must not compromise local autonomy** である。連合は相互運用のための仕組みであり、管理権限を共有する仕組みではない。

## 1. 全体構成

| レイヤー | 採用 |
|---|---|
| Backend | Go 1.27。標準 `net/http` のルーティング + `pgx/v5` |
| DB | PostgreSQL 18。メタデータ・権限・Outbox/Inbox・配信キューを一元管理 |
| Queue | DB ベースの Outbox。`FOR UPDATE SKIP LOCKED` でワーカーが取得。Redis 不要 |
| Git | Git CLI。bare repository + `git http-backend` による Smart HTTP |
| Frontend | React + Vite + TypeScript。ビルド成果物を Go バイナリに `embed` |
| Federation | 独自 JSON プロトコル **NP/1**。HTTPS + Ed25519 |
| 認証 | Argon2id パスワード、HttpOnly セッション Cookie、CSRF 対策、Personal Access Token |
| 署名 | インスタンス鍵 + アクター鍵（どちらも Ed25519）。HTTP は RFC 9421 方式 |

リポジトリ構成:

```text
cmd/nexora/                         # サーバー / CLI エントリ
internal/
  account/ auth/ identity/          # ユーザー、鍵、セッション、トークン
  permission/                       # ACL、ロール、インスタンスブロック
  repository/ git/                  # リポジトリ管理、Smart HTTP、Git 読み取り
  issue/ pullrequest/               # Issue、PR、レビュー、マージ
  federation/                       # 発見、署名検証、Outbox/Inbox、配信
  storage/ httpapi/ web/            # DB、REST API、静的 UI 配信
web/                                # React/Vite アプリ
protocol/np/v1/                     # 言語非依存の仕様書・JSON Schema・テストベクタ
migrations/                         # SQL マイグレーション
docs/PLAN.md, docs/adr/, docs/architecture.md
configs/ scripts/ tests/
```

`protocol/` は Go 実装から独立させ、JSON Schema（2020-12）と適合性テストベクタを置く。ローカル実行データ（Git リポジトリ、設定、ログ）は `D:\Nexora\var` 側に置き、ソースツリーを汚さない。

## 2. プロトコル設計: NP/1

### 既存技術からの取り入れ

- **ActivityPub**: actor / inbox / outbox モデル、WebFinger と well-known による発見、署名付き HTTP、非同期配信を採用。JSON-LD / ActivityStreams への準拠は MVP では行わない。
- **ForgeFed**: Repository を第一級の連合対象とし、Issue / PR / Fork を活動として扱う考え方を参考にする。ActivityPub / ForgeFed への対応やブリッジは行わず、Nexora Protocol (NP/1) のみを実装する。
- **Radicle**: Git オブジェクトの内容アドレス性、鍵ベースの主体識別、署名された協調オブジェクト、必要な相手だけに複製する考え方を採用。P2P gossip / Noise トランスポートは軽量性と HTTPS 中心の MVP 方針から今回は採用しない。

### 識別子と発見

- ユーザー表示: `alice@forge.example`、Actor URI: `https://forge.example/users/alice`
- リポジトリ URI: `https://forge.example/alice/project`
- イベント URI: `https://forge.example/federation/v1/events/{id}`
- 内部 ID は UUIDv7。公開 URL のユーザー名・リポジトリ名は正規化して一意にする。予約語（`explore`, `login`, `register`, `settings`, `users`, `api`, `federation`, `.well-known`, `admin` など）は使用不可。ユーザー名は MVP では変更不可。
- `GET /.well-known/nexora` でプロトコル版、エンドポイント、インスタンス公開鍵を公開。
- `GET /.well-known/webfinger?resource=acct:alice@host` で Actor URI を解決。`/.well-known/nodeinfo` も提供。
- 公開 Actor / Repository は `Accept: application/nexora+json` で NP 表現を返し、通常のブラウザには HTML を返す。Private オブジェクトは未認可の取得に対して存在を漏らさないよう 404 を返す。

### 真正性と認可

- **インスタンス鍵**: HTTP リクエスト署名用。RFC 9421 に沿って method、target URI、authority、content-digest、date、nonce を署名対象にする。
- **アクター鍵**: ユーザーごとの Ed25519 鍵。Actor ドキュメントに公開鍵を掲載し、そのアクターが起点の連合アクティビティ本文のハッシュを署名する。秘密鍵はホームインスタンスが暗号化して保管。
- 受信側は「HTTP 署名の検証 → 送信元インスタンスと Actor のホスト一致確認 → アクター署名検証 → 時刻ウィンドウ（±5分）と nonce によるリプレイ防止 → Event ID による重複排除 → ローカル権限による認可」の順で処理する。**真正性の検証と操作の認可は別々に行う。**
- インスタンスブロックは署名検証後、どの処理よりも先に適用する。レート制限は API と Federation を別枠にする。

### 所有権と権威

- Actor のプロフィールと鍵はホームインスタンスが管理する。
- Repository / Issue / コメント / PR / Review の正式状態は、そのオブジェクトを所有するインスタンスだけが変更できる。
- リモートからの操作は「意図（アクティビティ）」として所有インスタンスの Inbox に届き、所有インスタンスがローカル権限を検証して初めて正規イベントを生成・配信する。
- リモート Actor に付与できる権限は **Read / Write まで**。Owner と Admin は常にローカル Actor に限定し、連合先がローカルリポジトリの管理権限を取得できないようにする。

### イベントと配信

- イベント種別は仕様書で意味と権威を定義する: `actor.*`, `repository.*`, `issue.create/update/close/reopen/comment/delete`, `pull_request.create/update/review/merge/close`, `repository.grant/revoke/revoke.ack`。
- ローカル操作 → イベント生成 → Outbox 永続化 → 配信キュー → リモート Inbox → 検証 → 認可 → 処理、の非同期フロー。
- `outbox_events` / `deliveries` / `inbox_events` テーブルで管理。配信は指数バックオフ、最大試行回数、デッドレター、管理画面からの再送に対応。イベント ID と配信先インスタンスの組で一意性を保証する。
- 公開リポジトリのイベントは、そのスレッドに参加したインスタンスや購読先へ配信する。Private リポジトリのイベントを全インスタンスへブロードキャストする経路は作らない。

### Private Federation（仕様を先行確定）

- Private リポジトリは公開ディスカバリー、Explore、検索、公開 API、sitemap に一切出さない。未認可アクセスは 401/403 で存在を明かさず 404。
- アクセス権は `repository_grants(repository_id, actor_uri, role, granted_by, revoked_at)` で明示的に付与し、リモート Actor は最大 Write。付与・剥奪はローカル Owner/Admin のみが実行できる。
- Private イベントの配信先は、現在有効なグラントを持つ Actor のホームインスタンスだけ。イベントには `visibility` と明示的な `to`（配信対象）を含め、公開用 Outbox には出さない。
- リモート側の保持期間（TTL）、アクセス権剥奪イベント、キャッシュ削除の確認応答、再連合の禁止、監査ログをプロトコルに含める。
- **技術的限界も仕様に明記する**: すでに clone された Git データは回収できない。Private ソースから Public ターゲットへの PR はコミットを公開するため、作成時に明示的な確認を必須にし、マージ後のコミットは取り消せない。UI と仕様の両方で警告する。
- Private リポジトリの Git fetch は、リポジトリ・ref・PR に限定した短命のケイパビリティを発行し、対象インスタンスに紐付ける。通常の読み取り権限を汎用トークンとして配らない。

### PR と Git オブジェクト管理

- Direct Branch PR と Fork-based PR を同一モデルで扱う: `source_repo_uri`, `source_ref`, `target_repo_uri`, `target_ref`, 作成時点の `base_sha` / `head_sha`。
- 正式状態はターゲットリポジトリ所有インスタンスが管理する。ソース側は提案とコミット提供を行う。
- ターゲット側は PR 作成時に base/head コミットを取得し、隠し ref `refs/nexora/pr/<id>/base` と `refs/nexora/pr/<id>/head` に固定保存する。公開ソースは通常の Git 取得、Private ソースはケイパビリティ経由。ソース側の削除・非公開化後も PR の差分と状態を維持できる。
- マージはターゲットインスタンスが実行する。MVP は Merge Commit のみ。bare repository 上で `git merge-tree --write-tree` → `git commit-tree` → `git update-ref` を使い、head SHA の楽観的チェックで競合を防ぐ。コンフリクトは自動解決せずエラーとして返す。Squash / Rebase は後続フェーズ。
- PR のクローズ・マージ後のソースオブジェクト保持期間と削除方針を仕様で定義する。マージ済みコミットはターゲットの履歴の一部となるため削除対象外。

## 3. アプリケーション設計

### データモデル概要

- `actors`（ローカル/リモート共通の主体。将来 Organization を追加可能）, `users`, `actor_keys`, `sessions`, `api_tokens`
- `instances`, `instance_keys`, `instance_blocks`, `replay_nonces`
- `repositories`, `repository_members`, `repository_grants`, `protected_refs`
- `issues`, `issue_comments`, `labels`, `issue_labels`, `issue_assignees`
- `pull_requests`, `pull_request_reviews`, `pull_request_commits`
- `outbox_events`, `deliveries`, `inbox_events`, `federation_capabilities`
- `audit_logs`

`repositories.owner_actor_id` は Actor を参照する。ローカルリポジトリの Owner はローカル Actor に限定。Fork は `forked_from_uri` を持つ独立リポジトリとして開始し、Git オブジェクト共有の最適化は後回しにする。

### Git とリポジトリ

- bare repository を `data/repos/<repository-uuid>.git` に配置し、URL 名変更でストレージを移動しない。
- Clone URL は `https://host/{owner}/{repo}.git`。Git Smart HTTP は Go 側で認証・認可してから `git http-backend` に委譲する。
- Push は `git-receive-pack`。post-receive フックからローカルキューへ push イベントを記録し、Federation 用イベント生成につなげる。
- Commit 履歴、tree、blob、diff、raw ファイルは Git CLI の plumbing コマンドで取得。引数は `exec.Command` で渡し、シェル展開は使わない。ref 名・SHA・パスは厳密に検証する。
- 内部 PR 用の隠し ref `refs/nexora/pr/*` は `uploadpack.hideRefs` / `receivepack.hideRefs` でクライアントから隠し、pre-receive フックでクライアントからの更新を拒否する。
- 初期権限は Read / Write / Admin。Public は匿名 Read 可、Private は認証と権限必須。

### 認証・アカウント

- 最初の登録ユーザーをインスタンス管理者にする。登録は設定で無効化可能。
- パスワードは Argon2id。Web は HttpOnly + Secure + SameSite=Lax のセッション Cookie と CSRF トークン。
- Git HTTPS と REST API 用に Personal Access Token（ハッシュ保存、スコープ付き）を発行。
- MVP ではメール送信・パスキー・SSH は扱わない。アカウント復旧は管理者操作で対応。

### API・URL・UI

- URL は指定の構造に従う: `/explore`, `/login`, `/register`, `/settings`, `/users/{username}`, `/{username}/{repository}`, `/tree/{branch}`, `/commit/{sha}`, `/issues`, `/issues/{number}`, `/pulls`, `/pulls/{number}`。
- REST API は `/api/v1`、Federation は `/federation/v1`、Git は `/{owner}/{repo}.git/...`。SPA フォールバックはこれらを飲み込まないよう登録順を制御する。
- React 画面: Dashboard、Explore、Repository（概要・tree・blob・commit・diff）、Issues、Issue Detail、Pulls、PR Detail、Profile、Settings（プロフィール・トークン・鍵）、Login/Register、管理画面（ユーザー・インスタンスブロック・配信・監査ログ）。
- GitHub の模倣ではなく独自のデザイントークンとコンポーネントで構成。ライト/ダークテーマ、レスポンシブ、キーボード操作、フォーカス表示、コントラスト、`prefers-reduced-motion` に対応。ヘッダーに自インスタンスのドメインを常時表示し、リモート Actor / リポジトリには所属インスタンスのバッジとコピー可能な URI を付ける。
- Markdown はサーバー側でサニタイズし、CSP を設定する。

### セキュリティ・運用

- 外部 URL 取得は HTTPS 必須、プライベート/リンクローカル/ループバック IP を拒否、リダイレクトごとに再検証、タイムアウトとサイズ上限を設定（SSRF 対策）。テスト時のみループバック許可を明示設定。
- ログイン試行、API、Federation、Git ごとにレート制限。本文サイズ上限。
- 管理操作、権限変更、グラント、マージ、ブロックを監査ログに記録。
- ローカル開発は Postgres 18 の `nexora_dev` / `nexora_test` DB を使用。Docker はないためネイティブ Postgres 前提。本番は単一バイナリ + Postgres + リバースプロキシ TLS。

## 4. 実装フェーズ

### Phase 0: 計画・仕様・足場

- `D:\Nexora-Public` を Git リポジトリとして初期化し、AGPL-3.0-or-later、README、`.gitignore`、`docs/PLAN.md` を作成。
- `docs/adr/0001-np1-authority-private-federation-pr-objects.md` と `protocol/np/v1/spec.md` を作成。所有権・権威行列、署名方式、配信、Private Federation、PR オブジェクト保持を確定。
- `protocol/np/v1/schema/` に JSON Schema、`test-vectors/` に署名・イベント・権限の適合性ベクタを追加。
- Go サーバーの骨格（設定読み込み、DB 接続、マイグレーション、`/healthz`）、React/Vite/TypeScript の骨格、開発用スクリプト、CI 相当のチェック手順を用意。
- 完了条件: `go test ./...` と `npm run build` が通り、DB マイグレーションとヘルスチェックが動き、スキーマ検証テストが通る。

### Phase 1: 単一インスタンスのコア Forge

- アカウント、認証、Actor 鍵、セッション、PAT、権限、監査ログ。
- リポジトリ作成・設定・可視性・ACL、Private リポジトリのローカル保護、Git bare ストレージ。
- Git Smart HTTP の clone / fetch / push、branch / tag、commit / tree / blob / diff / raw 閲覧。
- Issue（作成・編集・クローズ・コメント・ラベル・担当者）。
- PR（Direct Branch、差分、レビュー Approve / Request Changes / Comment、Merge Commit、head SHA 固定、隠し ref）。
- React の主要画面とテーマ・アクセシビリティ対応。
- 完了条件: 2 ユーザーでリポジトリを作成し、実 Git コマンドで clone/push し、Issue と PR を Web から操作でき、権限テストと統合テストが通る。

### Phase 2: 公開 Federation

- NP/1 の Well-known / WebFinger / Actor / Repository 発見、鍵取得とキャッシュ。
- HTTP 署名検証、アクター署名検証、リプレイ/重複排除、SSRF 安全な取得、ブロック/許可、レート制限。
- DB Outbox/Inbox と非同期配信ワーカー、再試行、デッドレター。
- 公開リポジトリの Issue 作成・コメント・更新の連合。
- クロスインスタンスの公開 PR（ソースコミット取得、pin、レビュー、マージ）、ソース削除後の状態維持。
- 2 インスタンスをループバック上で動かす統合テスト。
- 完了条件: 2 インスタンス間で公開 Issue と PR の一連の操作が署名付き非同期配信で成立し、改ざん・リプレイ・重複・ブロック済みインスタンスが拒否される。

### Phase 3: Private Federation と運用硬化

- リモート Actor への Read / Write グラント発行・剥奪、Private イベントの対象限定配信、TTL、削除確認、再連合禁止。
- Private Git fetch ケイパビリティ、Private ソースからのクロスインスタンス PR、保持・削除ポリシー。
- 鍵ローテーション・失効、監査・管理 UI、バックアップ/復元手順、デプロイ文書、パッケージング。
- 完了条件: Private リポジトリの未認可インスタンスに情報が漏れないテスト、権限剥奪後の配信停止とキャッシュ削除確認、Private クロスインスタンス PR のテストが通る。

MVP は Phase 0〜2 とローカル Private リポジトリ保護まで。Private Federation は Phase 3 で完成させるが、仕様・DB スキーマ・隠し ref は Phase 0/1 から先に用意し、後から作り直さなくて済むようにする。

## 5. 検証方法

- Go 単体テスト: 権限マトリクス、名前検証、署名検証、リプレイ/重複排除、保持ポリシー、イベント権威。
- 統合テスト: ローカル Postgres（`nexora_test`）と実際の `git` CLI を使い、clone/fetch/push、PR マージ、コンフリクト拒否を確認。
- Federation 統合テスト: 2 つの `httptest` インスタンスをループバックで動かし、署名付き配送、再送、重複、ブロック、Private 情報の非漏洩を検証。テスト限定でループバック宛てを許可する。
- フロントエンド: TypeScript 型チェック、ビルド、主要画面のブラウザ操作確認（Phase 1 以降）。
- 実行コマンド例: `go test ./...`、`go test -tags=integration ./tests/...`、`npm --prefix web run build`、`scripts/check.ps1`（または Git Bash 用スクリプト）、`go run ./cmd/nexora --config ...`。
- PostgreSQL は `C:\Program Files\PostgreSQL\18\bin\psql.exe` を使用してローカル DB を作成し、マイグレーションを適用する。

## 6. 参考仕様

- [ActivityPub (W3C Recommendation)](https://www.w3.org/TR/activitypub/)
- [ForgeFed](https://forgefed.org/) / [forgefed/forgefed](https://github.com/forgefed/forgefed)
- [Radicle](https://radicle.dev/)
- [RFC 9421: HTTP Message Signatures](https://www.rfc-editor.org/rfc/rfc9421)
- [RFC 9530: Digest Fields](https://www.rfc-editor.org/rfc/rfc9530)
