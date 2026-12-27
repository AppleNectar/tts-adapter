# TTS Adapter (Windows Single Binary)

HTTPでテキストを受信し、音声合成（TTS）して PC スピーカーから自動再生＆履歴管理する Windows 向けシングルバイナリアプリです。

- **単体完結（内蔵エンジンモード・既定）**: Windows ネイティブ版 [`irodori-cpu-windows`](https://github.com/AppleNectar/irodori-cpu-windows) を `.exe` 内に同梱しており、**WSL2 や外部サーバーの準備なし**で動作します（モデル初回取得・起動停止・ログ表示・固定ボイス作成まで管理画面で完結）。
- **外部サーバーモード（切替可能）**: 従来通り、任意の **OpenAI 互換 TTS API サーバー**（`POST /v1/audio/speech` で WAV を返すもの）を管理画面の「設定・接続」タブから指定して接続することもできます。

## 主な機能
- **内蔵 TTS エンジン管理**: `irodori-cpu-windows.exe` を起動時に `data/bin/` へ自動展開し、`127.0.0.1` 空きポート＋セッション専用 APIキーで裏起動（Windows Job Object でアプリ終了時に確実に停止）。モデルは `data/models/` へ SHA-256 検証付きで自動取得・進捗表示
- **固定ボイス管理 UI**: 既存の `.voice.gguf` ファイルのアップロード登録、参照 WAV ファイルからの変換、またはサンプル音声の自動生成に対応し、内蔵エンジン起動時に自動で `--add-voice` として渡して長文読み上げに即利用可能
- **外部受信 HTTP API (`127.0.0.1:8090`) & 外部連携（ngrok 内蔵 / 自前リレー）**: サーバー発行の APIキー（`Authorization: Bearer <key>` または `X-API-Key`）と **E2E 暗号化（X25519 + HKDF-SHA256 + AES-256-GCM）が必須**（平文リクエストは全面拒否）。**ngrok（`ngrok-go`）を内蔵**しており無料アカウント 1 つで外部公開できるほか、上級者向けに Cloudflare Workers 自前リレーや Cloudflare Tunnel にも対応
- **管理コンソール (`127.0.0.1:8091`)**: バイナリ内蔵Web UI（履歴閲覧・検索・PC再再生・ブラウザ試聴・WAVダウンロード・削除・APIキー発行/失効・E2E公開鍵管理/ローテーション・ngrok / Cloudflare リレー接続設定・外部 API アクセスログ監視・内蔵エンジン管理・外部バックエンド疎通確認）

> **はじめての方へ（一般ユーザー向けガイド）**  
> ダウンロード・展開・初回モデル取得・外部連携までの手順をまとめています：
> - **[はじめてガイド（ダウンロード〜初期設定）](docs/getting-started.md)**
> - **[インターネット連携ガイド（ngrok・無料）](docs/ngrok-guide.md)**
- **自動再生パイプライン**: 合成キュー → WAV保存 → WASAPI直列再生キュー（音量・ミュート・一時停止・スキップ・全停止・自動再生ON/OFF）
- **Windowsタスクトレイ常駐**: 単一 `.exe` で起動し、トレイメニューから管理画面オープン・自動再生切替・停止・終了を操作可能

## アーキテクチャ

```mermaid
flowchart LR
    Client["外部クライアント\n(Muse / curl等)"] -->|"HTTPS + X-API-Key\n+ E2E暗号文"| Edge["内蔵 ngrok (*.ngrok-free.app)\nまたは Cloudflare リレー / Tunnel"]
    Edge <-->|"外向きトンネル接続"| RelayClient["内蔵外部接続クライアント\n(ngrok-go / relay)"]
    Edge -.->|"Tunnel 経由の場合"| PublicAPI["受信 HTTP API\n127.0.0.1:8090"]
    Browser["ローカルブラウザ\n(管理コンソール)"] <-->|"REST + SSE\n(CSRF / Host検証)"| AdminAPI["管理 HTTP API & UI\n127.0.0.1:8091"]

    subgraph App["tts-adapter.exe (Windows Single Binary)"]
        RelayClient --> PublicAPI
        PublicAPI --> Auth["API Key 認証 (SHA-256)\n+ E2E復号 (DPAPI保護鍵)"]
        Auth --> SynthQ["合成キュー\n(直列ワーカー)"]
        SynthQ -->|"メタデータ・WAV保存"| Storage["SQLite (data/app.db)\n+ data/audio/*.wav"]
        SynthQ --> PlayQ["再生キュー\n(直列プレイヤー)"]
        PlayQ --> AudioOut["Windows WASAPI\nスピーカー出力"]
        AdminAPI <--> Storage
        AdminAPI <--> PlayQ
        AdminAPI <--> Auth
        AdminAPI <--> RelayClient
        AdminAPI <--> EmbMgr["内蔵エンジン管理\n(展開 / モデルDL / ボイス)"]
        Tray["Windows タスクトレイ"] <--> PlayQ
        Tray -->|"管理画面を開く"| Browser
    end

    EmbMgr -.->|"子プロセス管理 (Job Object)"| EmbTTS["内蔵 irodori-cpu-windows.exe\n(127.0.0.1:空きポート + Bearer)"]
    SynthQ -->|"内蔵モード"| EmbTTS
    SynthQ -->|"外部モード"| ExtTTS["任意の OpenAI互換 TTS サーバー\n(例: 別PC / WSL2 / 外部API)"]
```

## TTS バックエンド（内蔵モード / 外部モード）

### 1. 内蔵エンジンモード（既定・WSL2 不要）
1. `tts-adapter.exe --open` を起動して管理画面を開きます。
2. **「内蔵エンジン・ボイス」**タブで推奨モデル（例: `irodori-tts-v5-mf`、約 1.65 GB）の **「取得して起動」** をクリックします（`data/models/` にダウンロード・SHA-256 検証され、そのまま起動します）。
3. 長文（複数文）を読み上げる場合は、同タブの **「固定ボイス管理」** から手元の `.voice.gguf` をアップロード登録（または参照 WAV 変換／サンプル自動作成）すると、内蔵エンジン起動時に自動で `--add-voice` として渡されます。
4. 次回起動時からは、モデルが取得済みであればアプリ起動と同時に内蔵エンジンが裏で自動起動します。

### 2. 外部サーバーモード（任意の OpenAI 互換 TTS サーバー）
管理画面の **「設定・接続」** タブで **「外部 TTS サーバー」** を選ぶと、従来通り任意のサーバー URL を指定できます（既存 `data/app.db` からのアップグレード時は自動で外部モードが引き継がれます）。

- バックエンド要件: `POST <base_url>/v1/audio/speech` に以下の JSON を受け取り、**WAV 形式の音声バイナリ**を返すこと：
  ```json
  { "model": "...", "input": "...", "voice": "...", "response_format": "wav" }
  ```
- 管理画面の疎通確認ボタンは `GET <base_url>/v1/models` へリクエストして応答を確認します。

## 入手・ビルド方法

[Releases](https://github.com/AppleNectar/tts-adapter/releases) から **`tts-adapter-windows-amd64.zip`**（`irodori-cpu-windows.exe` 同梱済み）をダウンロードして展開します（展開すると `tts-adapter/` フォルダ配下に `tts-adapter.exe` とドキュメント一式が収まります。初回導入の詳しい手順は **[docs/getting-started.md](docs/getting-started.md)** を参照）。

ソースからビルドする場合は Go 環境で以下を実行します：

```powershell
# 1. 同梱用の irodori-cpu-windows バイナリを取得・SHA-256検証・圧縮配置（初回または更新時）
.\scripts\fetch-irodori.ps1

# 2. タスクトレイ常駐版をビルド（コンソールウィンドウ非表示）
$env:CGO_ENABLED="0"
go build -trimpath -ldflags="-s -w -H windowsgui" -o tts-adapter.exe ./cmd/tts-adapter

# デバッグ用（コンソールログ表示あり）
go build -o tts-adapter.exe ./cmd/tts-adapter
```

※ `scripts/fetch-irodori.ps1` を実行せずにビルドした場合でも、外部サーバーモード専用バイナリとしてコンパイル・動作します。

## 起動方法

`tts-adapter.exe` を起動します（初回は `--open` を付けると管理画面が自動で開きます）:

```powershell
.\tts-adapter.exe --open
```

オプション:
- `--public-addr 127.0.0.1:8090` : 外部受信APIのリッスンアドレス（LAN内から直接受ける場合のみ `0.0.0.0:8090` を指定）
- `--admin-addr 127.0.0.1:8091` : ローカル管理画面のリッスンアドレス
- `--data-dir ./data` : SQLite DB・音声・内蔵バイナリ展開先・モデル・ボイス保存先
- `--no-tray` : タスクトレイなしで起動（ヘッドレス/CLI確認用）
- `--open` : 起動時にブラウザで管理画面を開く
- `--version` : バージョンを表示して終了

## 外部 API 仕様

### 認証と E2E 暗号化（必須）
すべての外部公開エンドポイント（`/api/v1/health`・`/api/v1/speak`・`/api/v1/jobs/{id}`）は、管理画面の **「APIキー・E2E暗号化」** タブで発行した API キーおよびレート制限が必須です。以下のいずれかのヘッダで指定します：

- `Authorization: Bearer <発行したAPIキー>`
- `X-API-Key: <発行したAPIキー>`

さらに **`POST /api/v1/speak` は E2E 暗号化（`X25519-HKDF-SHA256-AES-256-GCM`）が必須** です。平文 JSON（`{"text": "..."}`）は拒否されます。
- 初回起動時に X25519 鍵ペアが自動生成され、秘密鍵は Windows DPAPI（現在ユーザー限定）で保護してローカル SQLite に保存されます（秘密鍵は外部へ出力されません）。
- 管理画面から **公開鍵と `kid`** をコピーしてクライアント側へ設定し、鍵ローテーション時は旧鍵が自動で `decrypt_only`（移行猶予）へ移ります。

---

### `POST /api/v1/speak`
E2E 暗号化されたテキストを受信・復号して音声合成キューに投入します（非同期処理のため即座に `202 Accepted` を返します）。  
リクエストボディの上限は **64 KiB**、復号後 `text` の文字数上限は **4,000文字** です。

#### 外側エンベロープ JSON（リクエストボディ）
```json
{
  "v": 1,
  "alg": "X25519-HKDF-SHA256-AES-256-GCM",
  "kid": "ek_20261227_a1b2c3",
  "epk": "<base64url(32B 一時X25519公開鍵)>",
  "salt": "<base64url(32B ランダムソルト)>",
  "nonce": "<base64url(12B ランダムナンス)>",
  "ciphertext": "<base64url(暗号文 || 16B GCM認証タグ)>"
}
```
- 公開鍵・`epk`・`salt`・`nonce`・`ciphertext` はすべてパディングなし `base64url`（RFC 4648 §5、Node.js の JWK `x` および `toString("base64url")` と同一形式）。
- **HKDF-SHA256**: `ikm = X25519(ephemeral_priv, server_pub)`、`salt` = 上記 32B、`info = "tts-adapter:e2ee:v1:" + kid`、出力 32B（AES-256 鍵）。
- **AAD（UTF-8・LF区切り）**: `tts-adapter:speak:v1\n1\nX25519-HKDF-SHA256-AES-256-GCM\n<kid>\n<epk>\n<salt>\n<nonce>`

#### 内側平文 JSON（暗号化対象）

| フィールド | 型 | 必須 | デフォルト | 説明 |
|---|---|---|---|---|
| `msg_id` | `string` | 必須 | - | リプレイ防止用の一意なID（16〜128文字、UUIDv4 推奨） |
| `ts` | `integer` | 必須 | - | 送信時刻（UNIX 秒・サーバー時刻から ±5 分以内） |
| `text` | `string` | 必須 | - | 読み上げるテキスト（空白のみ不可・最大 4,000 文字） |
| `model` | `string` | 任意 | 管理画面の設定値（初期値: `irodori-tts-v5-mf`） | TTS バックエンドに渡すモデル名 |
| `voice` | `string` | 任意 | 管理画面の設定値（初期値: `none`） | TTS バックエンドに渡す Voice 指定 |
| `auto_play` | `boolean` | 任意 | `true` | 生成後に自動でPC再生するか（管理画面側の自動再生がOFFの場合は再生されません） |

#### レスポンス JSON（`202 Accepted`）
中継経路へ本文やモデル指定が漏れないよう、最小限のメタデータのみを返します：
```json
{
  "job_id": "20261223T123045.123456-a1b2c3d4",
  "status": "queued"
}
```

#### エラーレスポンス
- `400 Bad Request`: 平文リクエスト、JSON/エンベロープ不正、未知・失効済み鍵、復号失敗、タイムスタンプ範囲外、`text` 空または 4,000 文字超過
- `401 Unauthorized`: APIキー未指定、不正、または失効済み
- `409 Conflict`: 既に使用済みの `msg_id`（リプレイ検知）
- `429 Too Many Requests`: アプリ内レート制限超過
- `503 Service Unavailable`: 合成キュー満杯（しばらく待って再試行）
- `500 Internal Server Error`: サーバー内部エラー

```json
{
  "error": "invalid or revoked API key"
}
```

---

### `GET /api/v1/jobs/{id}`
指定した `job_id` の生成・再生ステータスを取得します（**自身のAPIキーで作成したジョブのみ参照可能**）。  
E2E 秘匿性を維持するため、`text`・`model`・`voice`・`audio_path` などの平文情報は返さず、ステータスと時刻・再生時間のみを返します。

#### `status` の値
| 値 | 意味 |
|---|---|
| `queued` | 合成キューで待機中 |
| `synthesizing` | TTS バックエンドで音声合成中 |
| `ready` | 合成・保存完了（再生待ち、または自動再生OFF） |
| `playing` | PCスピーカーで再生中 |
| `played` | 再生完了 |
| `failed` | 合成失敗（詳細は管理画面で確認） |

---

### `GET /api/v1/health`
本サーバーの死活確認エンドポイントです（**API キー認証およびレート制限が必須**・内部構成情報は返しません）。未認証リクエストには `401 Unauthorized` を返し、自宅 PC の稼働状態が第三者から観測されないようにしています。

```json
{
  "status": "ok"
}
```

---

### 送信例（Node.js 暗号化ヘルパー + curl）

依存ゼロの暗号化ヘルパー [`scripts/e2ee-encrypt.mjs`](scripts/e2ee-encrypt.mjs)（または管理画面の「APIキー・E2E暗号化」タブからコピーできるスクリプト）を使って暗号化し、送信します：

```bash
echo '{"text":"こんにちは、E2E暗号化テストです。"}' | \
  node scripts/e2ee-encrypt.mjs --kid <管理画面のkid> --pub <管理画面の公開鍵> | \
  curl -X POST http://127.0.0.1:8090/api/v1/speak \
    -H "X-API-Key: <発行したAPIキー>" \
    -H "Content-Type: application/json" \
    --data-binary @-
```

※ Muse などの AI エージェントから連携する場合は、**APIキーをプロンプトやスクリプトへ平文で書かず、コネクターのシークレットストレージ（`X-API-Key` 自動付与）へ格納し、スクリプト側には公開鍵と `kid` のみを持たせる運用**を推奨します。

---

## インターネット経由での外部公開

### 方法 A：内蔵 ngrok（標準・おすすめ・無料アカウント 1 つ）

`tts-adapter.exe` に `ngrok-go` を内蔵しているため、追加ソフトのインストールや独自ドメイン購入なしで外部公開できます。  
詳しい手順・セキュリティ説明・Q&A は **[インターネット連携ガイド（docs/ngrok-guide.md）](docs/ngrok-guide.md)** を参照してください。

1. [ngrok](https://dashboard.ngrok.com/signup) で無料アカウントを作成（Google ログイン可・クレジットカード不要）。
2. ダッシュボードから **Authtoken** と無料の **固定ドメイン**（`*.ngrok-free.app` 等）をコピー。
3. 管理画面の **「設定・接続」** タブ → **「インターネット連携（ngrok・無料）」** へ貼り付けて **「保存して接続」** をクリック（Authtoken は Windows DPAPI で保護保存されます）。
4. 接続後に表示される **「AI エージェント用セットアップ指示文をコピー」** ボタンを押して対象のエージェントへ貼り付けます（APIキーは指示文に含めず、エージェント側の安全なシークレット登録機能で入力します）。
   - 連携を停止する方法（アプリ側の切断・ngrok 側の Authtoken 無効化／ドメイン削除）は **[docs/ngrok-guide.md#インターネット連携を停止する方法](docs/ngrok-guide.md#インターネット連携を停止する方法)** を参照してください。

### 方法 B：Cloudflare Workers 自前リレー（上級者向け・CLI 構築・エッジ遮断あり）

Wrangler CLI を使ってご自身の Cloudflare アカウントにリレー Worker（[`relay/cloudflare-worker/`](relay/cloudflare-worker/)）をデプロイすると、エッジ側での `X-API-Key` SHA-256 事前遮断・レート制限と 1 日 10 万リクエストの無料枠を利用できます。  
デプロイ手順は **[relay/cloudflare-worker/README.md](relay/cloudflare-worker/README.md)** を参照し、管理画面の「設定・接続」タブ → **「上級者向け：Cloudflare Workers 自前リレー」** へ設定してください。

---

## Cloudflare Tunnel を使った外部公開（独自ドメインをお持ちの場合）

### 前提条件
- Cloudflare アカウントおよび Cloudflare で DNS 管理しているドメインがあること
- `tts-adapter.exe` をデフォルト設定（受信API `127.0.0.1:8090` / 管理画面 `127.0.0.1:8091`）で起動すること
  - `0.0.0.0` に広げず `127.0.0.1:8090` 待ち受けのままにすることで、公開面を Tunnel 経由のみに集約でき、Windows ファイアウォールの受信許可も不要になります。
- **公開するのは `127.0.0.1:8090` のみ**（管理画面 `8091` や TTS バックエンド `8080` は公開しないこと）
- 転送先 URL には `localhost:8090` ではなく必ず **`127.0.0.1:8090`** を指定すること
  - Windows 環境では `localhost` が IPv6（`::1`）に解決され、`502 Bad Gateway` になる場合があります。
- `cloudflared` の導入（Windows の例）:
  ```powershell
  winget install --id Cloudflare.cloudflared --exact
  ```

### 方法1：Cloudflare ダッシュボードで設定する場合（リモート管理）
1. Cloudflare ダッシュボードの **「ネットワーク → Tunnels」** からトンネルを作成し、画面の案内に従って本PCの `cloudflared` を接続する。
2. 作成したトンネルの **ルート（パブリックホスト名）** を追加する：
   - **サブドメイン / ドメイン**: 未使用のサブドメイン（例: `tts` / `example.com`）※ 既存の DNS レコードと重複不可
   - **パス（任意）**: `api/v1`（または空欄）
   - **サービス タイプ**: `HTTP`
   - **サービス URL**: `127.0.0.1:8090`

### 方法2：`cloudflared` CLI で設定する場合（ローカル設定ファイル管理）

```powershell
# 1. Cloudflare アカウントへログイン（ブラウザ認証が開き cert.pem が保存されます）
cloudflared tunnel login

# 2. トンネルを作成（出力される Tunnel UUID を控える）
cloudflared tunnel create tts-adapter

# 3. DNS レコード（CNAME）をトンネルに紐付け
cloudflared tunnel route dns tts-adapter tts.example.com
```

次に `%USERPROFILE%\.cloudflared\config.yml` を作成します（`<TUNNEL_UUID>` と `<ユーザー名>` は環境に合わせて置き換え）：

```yaml
tunnel: <TUNNEL_UUID>
credentials-file: C:\Users\<ユーザー名>\.cloudflared\<TUNNEL_UUID>.json

ingress:
  - hostname: tts.example.com
    path: ^/api/v1(/.*)?$
    service: http://127.0.0.1:8090
  - service: http_status:404
```

トンネルを起動します：

```powershell
# フォアグラウンドで起動して動作確認
cloudflared tunnel run tts-adapter

# （任意）Windows サービスとして常駐登録する場合（管理者権限 PowerShell）
cloudflared service install
```

### 推奨：WAF でのエッジ保護（セキュリティ ルール）
対象ドメインの管理画面から **「セキュリティ → セキュリティ ルール → ルールを作成」** を開き、以下を設定しておくと `tts-adapter` に到達する前に Cloudflare エッジで不正アクセスを遮断できます。

- **カスタムルール（`X-API-Key` 1本でエッジ遮断と本アプリ認証を両立する例）**
  - アクション: **ブロック（Block）**
  - 式（厳密一致・少数クライアント向け）:
    ```text
    (http.host eq "tts.example.com" and not any(http.request.headers["x-api-key"][*] eq "ttsa_ここに発行したAPIキー"))
    ```
  - 式（プレフィックス一致・管理画面からキーを頻繁に増減する場合）:
    ```text
    (http.host eq "tts.example.com" and not any(starts_with(http.request.headers["x-api-key"][*], "ttsa_")))
    ```
  - ※ ブラウザログイン型の Cloudflare Access は API クライアントをログイン画面へリダイレクトして失敗させるため被せないでください（Cloudflare 側でも二重認証したい場合は Service Token を使用）。
- **レート制限ルール**: `http.host eq "tts.example.com" and http.request.uri.path eq "/api/v1/speak"` に対して連打制限（例: 10秒間に10回超でブロック）を設定。

### 開通確認

```bash
# 疎通確認（APIキー必須）
curl -H "X-API-Key: <発行したAPIキー>" https://tts.example.com/api/v1/health

# E2E 暗号化＋音声生成＆自動再生テスト
echo '{"text":"Cloudflare Tunnel 経由の E2E 暗号化テストです。"}' | \
  node scripts/e2ee-encrypt.mjs --kid <管理画面のkid> --pub <管理画面の公開鍵> | \
  curl -X POST https://tts.example.com/api/v1/speak \
    -H "X-API-Key: <発行したAPIキー>" \
    -H "Content-Type: application/json" \
    --data-binary @-
```

---

## セキュリティ・利用時の注意点

### 1. 公開範囲の制限（重要）
- **外部公開してよいのは受信API（`127.0.0.1:8090`）のみ** です。
- **管理コンソール（`127.0.0.1:8091`）および TTS バックエンド（例: `127.0.0.1:8080`）は認証なしのため、絶対に外部公開しないでください。**
- デフォルトは `127.0.0.1` 待ち受けです。LAN内の別端末から直接アクセスしたい場合のみ `--public-addr 0.0.0.0:8090` を明示指定してください（その場合、LAN内は平文HTTP通信になります）。

### 2. 通信経路とペイロードの扱い
- `POST /api/v1/speak` は **E2E 暗号化（X25519 + HKDF-SHA256 + AES-256-GCM）が必須** のため、ngrok・Cloudflare Workers リレー・Cloudflare Tunnel 等のプロキシで TLS が一時終端されても、本文（`text`・`model`・`voice`）は中継事業者から復号できません。またレスポンス側にも復号後の本文は返しません。
- ただし、認証ヘッダ（`X-API-Key`）や送信時刻・暗号文サイズ・`job_id`・ステータス等のメタデータは保護のため **HTTPS 終端（ngrok / Cloudflare 等）または VPN 経由** での接続を前提としてください。
- **ngrok 無料プラン利用時の補足**: ngrok 無料プランではエッジ側での `X-API-Key` 事前遮断が行えないため、未認証リクエストも自宅 PC の `tts-adapter` までは到達します。ただし `tts-adapter` 内蔵トンネルは公開 API（`/api/v1/health`, `/api/v1/speak`, `/api/v1/jobs/{id}`）のみへ直結し（管理画面 `8091` や TTS バックエンドは一切非公開）、到着直後にアプリ内レート制限（`429`）・64 KiB 上限（`413`）・SHA-256 API キー認証（`401`）・E2E 復号・リプレイ防止（`409`）を適用します。エッジ事前遮断が必要な場合は Cloudflare Workers 自前リレーまたは Cloudflare Tunnel + WAF をご利用ください。

### 3. ローカル保存データと秘密鍵・機密情報の取り扱い
- E2E 復号用の秘密鍵、ngrok の Authtoken、Cloudflare リレー接続トークン（`RELAY_TOKEN`）は Windows DPAPI（現在ユーザー限定・用途別エントロピー）で保護して `data/app.db` に保存されます（別ユーザーや別 PC へ `app.db` をコピーしても復号できません）。
- 一方、復号後のテキストは `data/app.db`（SQLite）、生成された音声は `data/audio/` 配下に **平文で保存** されます。また、自動再生ON時はスピーカーから音声として出力されます。
- **パスワード、APIキー、個人情報などの機密情報は送信しないでください。**
- 物理盗難や共有PCでの閲覧リスクを抑えるため、OS標準のディスク暗号化（BitLocker等）の有効化と、管理画面からの履歴保持件数（`max_history`）の適切な設定を推奨します。

### 4. APIキー管理とDoS対策
- 発行した APIキー（`ttsa_...`）は発行時の1回のみ表示され、DBには SHA-256 ハッシュのみ保存されます。漏洩した疑いがある場合は、管理画面から速やかに **失効（Revoke）** してください。なお、APIキーの失効だけでは ngrok 等の外部経路自体は閉じないため、外部からの到達自体を止めたい場合は **[インターネット連携を停止する方法](docs/ngrok-guide.md#インターネット連携を停止する方法)** に従ってアプリ側の切断および ngrok 側の Authtoken 無効化・ドメイン削除を行ってください。
- 本アプリ側でもリクエストサイズ上限（64 KiB）・文字数上限（4,000文字）・アプリ内レート制限・リプレイ防止・キュー上限を設けており、復号前に API キーを検証します。外部公開時は Cloudflare WAF 等で **レート制限（Rate Limiting）** やヘッダ検証を併用すると、より確実に負荷攻撃を防げます。

---

## 免責事項

- 本ソフトウェアは「現状のまま（AS IS）」提供されます。特定の目的への適合性、完全性、安全性、継続的な動作を保証するものではありません。
- 本ソフトウェアの利用（外部公開時の設定不備、APIキーや送信テキストの漏洩、音声再生・CPU/GPU負荷による影響、生成データの消失等を含む）によって生じたいかなる損害についても、作者は一切の責任を負いません。自己の責任においてご利用ください。
- 別途利用する TTS サーバー（`irodori-cpu` 等）、音声合成モデル、および参照音声（ボイスデータ）の利用規約・ライセンス・権利関係については、それぞれの提供元の条件に従ってください。

---

## ライセンス

- 本リポジトリ: [MIT License](LICENSE) © 2026 AppleNectar
- 同梱バイナリ [`irodori-cpu-windows`](https://github.com/AppleNectar/irodori-cpu-windows)（ベース: [`nyosegawa/irodori-cpu`](https://github.com/nyosegawa/irodori-cpu)）: [Apache License 2.0](THIRD_PARTY_LICENSES/irodori-cpu-windows-LICENSE.txt)
- 静的リンク済み Go 標準ライブラリ・サードパーティ依存モジュール: [THIRD_PARTY_LICENSES/GO_DEPENDENCIES.txt](THIRD_PARTY_LICENSES/GO_DEPENDENCIES.txt)（概要: [THIRD_PARTY_LICENSES/README.md](THIRD_PARTY_LICENSES/README.md)）
- 音声合成モデル（Irodori-TTS v5 シリーズ / Semantic-DACVAE）: MIT License（本人の同意ない声の模倣やなりすまし等の倫理的利用制限あり。利用前に各モデルカードを確認してください）
