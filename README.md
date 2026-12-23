# TTS Adapter (Windows Single Binary)

HTTPでテキストを受信し、別途稼働する **OpenAI 互換 TTS API サーバー**（`POST /v1/audio/speech` で WAV 音声を返すもの）で音声に変換し、生成された WAV を自動再生＆履歴管理する Windows 向けシングルバイナリアプリです。

バックエンドの初期値には [`irodori-cpu`](https://github.com/nyosegawa/irodori-cpu) を例として設定していますが、OpenAI 互換の `/v1/audio/speech`（WAV 出力対応）を提供する TTS サーバーであれば、管理画面から接続先 URL・モデル・Voice を変更することで広く利用できます。

## 主な機能
- **外部受信 HTTP API (`127.0.0.1:8090`)**: サーバー発行の APIキー（`Authorization: Bearer <key>` または `X-API-Key`）が必須。デフォルトはローカル待ち受け（Cloudflare Tunnel 等のリバースプロキシ経由での公開を推奨）
- **管理コンソール (`127.0.0.1:8091`)**: バイナリ内蔵Web UI（履歴閲覧・検索・PC再再生・ブラウザ試聴・WAVダウンロード・削除・APIキー発行/失効・TTSバックエンド疎通確認）
- **自動再生パイプライン**: 合成キュー → WAV保存 → WASAPI直列再生キュー（音量・ミュート・一時停止・スキップ・全停止・自動再生ON/OFF）
- **Windowsタスクトレイ常駐**: 単一 `.exe` で起動し、トレイメニューから管理画面オープン・自動再生切替・停止・終了を操作可能

## アーキテクチャ

```mermaid
flowchart LR
    Client["外部クライアント\n(AIエージェント / curl等)"] -->|"HTTPS + API Key"| Tunnel["Cloudflare Tunnel 等\n(任意 / WAF・レート制限)"]
    Tunnel -->|"POST /api/v1/speak"| PublicAPI["受信 HTTP API\n127.0.0.1:8090"]
    Browser["ローカルブラウザ\n(管理コンソール)"] <-->|"REST + SSE\n(CSRF / Host検証)"| AdminAPI["管理 HTTP API & UI\n127.0.0.1:8091"]

    subgraph App["tts-adapter.exe (Windows Single Binary)"]
        PublicAPI --> Auth["API Key 認証\n(SHA-256)"]
        Auth --> SynthQ["合成キュー\n(直列ワーカー)"]
        SynthQ -->|"メタデータ・WAV保存"| Storage["SQLite (data/app.db)\n+ data/audio/*.wav"]
        SynthQ --> PlayQ["再生キュー\n(直列プレイヤー)"]
        PlayQ --> AudioOut["Windows WASAPI\nスピーカー出力"]
        AdminAPI <--> Storage
        AdminAPI <--> PlayQ
        AdminAPI <--> Auth
        Tray["Windows タスクトレイ"] <--> PlayQ
        Tray -->|"管理画面を開く"| Browser
    end

    SynthQ -->|"POST /v1/audio/speech"| TTS["OpenAI互換 TTS サーバー\n例: WSL2 上の irodori-cpu\n(127.0.0.1:8080)"]
```

## TTS バックエンドの要件と構築例

### バックエンド要件
- `POST <base_url>/v1/audio/speech` に以下の JSON を受け取り、**WAV 形式の音声バイナリ**を返すこと（現状、バックエンド側への認証ヘッダ付与は未対応のためローカル／プライベート環境での稼働を想定）：
  ```json
  { "model": "...", "input": "...", "voice": "...", "response_format": "wav" }
  ```
- 管理画面の疎通確認ボタンは `GET <base_url>/v1/models` へリクエストして応答を確認します。

### バックエンド例：`irodori-cpu` を使う場合の注意点
- **Windows 非対応のため WSL2 が必要**: `irodori-cpu` は Linux / macOS 向けであり Windows ネイティブ非対応のため、Windows 環境では **WSL2（Ubuntu 等）** 上にセットアップして稼働させます。WSL2 の localhost フォワーディング機能により、Windows 側の `tts-adapter.exe` からそのまま `http://127.0.0.1:8080` で接続できます。
- **長いテキスト（複数文）は声のモデル固定が必要**: `irodori-cpu` で `voice: "none"` を指定するとリクエストごとにランダムな声質が選ばれるため、複数文に分割される長文を送るとチャンク間で声が変わるのを防ぐ仕様により **`HTTP 400` エラー**になります。長文を読み上げる場合は、参照音声から作成した `.voice.gguf` を `--add-voice` で登録して起動し、管理画面の「設定」タブで **デフォルト Voice** にその名前を指定してください。
  ```bash
  # WSL2 (Ubuntu) 側での起動例（固定ボイスを登録）
  irodori-cpu serve irodori-tts-v5-mf --add-voice myvoice=/path/to/myvoice.voice.gguf
  ```
  ※ 参照音声ファイルが手元にない場合は、`irodori-cpu say` で短いサンプル WAV を生成してから `irodori-cpu voice sample.wav myvoice.voice.gguf` で固定ボイスを作成できます。

## 入手・ビルド方法

[Releases](https://github.com/AppleNectar/tts-adapter/releases) からビルド済みの `tts-adapter-windows-amd64.exe` をダウンロードするか、Go 環境でソースからビルドします：

```powershell
# タスクトレイ常駐版（コンソールウィンドウ非表示）
go build -trimpath -ldflags="-s -w -H windowsgui" -o tts-adapter.exe ./cmd/tts-adapter

# デバッグ用（コンソールログ表示あり）
go build -o tts-adapter.exe ./cmd/tts-adapter
```

## 起動方法

1. 別途 OpenAI 互換 TTS サーバーを起動しておきます（`irodori-cpu` を WSL2 で起動する例）:
   ```powershell
   wsl -d Ubuntu -- ~/.local/bin/irodori-cpu serve irodori-tts-v5-mf --add-voice myvoice=/path/to/myvoice.voice.gguf
   ```
2. `tts-adapter.exe` を起動します（初回は `--open` を付けると管理画面が自動で開きます）:
   ```powershell
   .\tts-adapter.exe --open
   ```
   オプション:
   - `--public-addr 127.0.0.1:8090` : 外部受信APIのリッスンアドレス（LAN内から直接受ける場合のみ `0.0.0.0:8090` を指定）
   - `--admin-addr 127.0.0.1:8091` : ローカル管理画面のリッスンアドレス
   - `--data-dir ./data` : SQLite DBと音声ファイルの保存先
   - `--no-tray` : タスクトレイなしで起動（ヘッドレス/CLI確認用）
   - `--open` : 起動時にブラウザで管理画面を開く
   - `--version` : バージョンを表示して終了

## 外部 API 仕様

### 認証
`/api/v1/health` 以外のエンドポイントは、管理画面の「APIキー管理」タブで発行したAPIキーが必須です。以下のいずれかのヘッダで指定します：

- `Authorization: Bearer <発行したAPIキー>`
- `X-API-Key: <発行したAPIキー>`

---

### `POST /api/v1/speak`
テキストを受信して音声合成キューに投入します（非同期処理のため即座に `202 Accepted` を返します）。  
リクエストボディの上限は **1MB**、`text` の文字数上限は **4,000文字** です。

#### リクエスト JSON

| フィールド | 型 | 必須 | デフォルト | 説明 |
|---|---|---|---|---|
| `text` | `string` | 必須 | - | 読み上げるテキスト（空白のみ不可） |
| `model` | `string` | 任意 | 管理画面の設定値（初期値: `irodori-tts-v5-mf`） | TTS バックエンドに渡すモデル名 |
| `voice` | `string` | 任意 | 管理画面の設定値（初期値: `none`） | TTS バックエンドに渡す Voice 指定 |
| `auto_play` | `boolean` | 任意 | `true` | 生成後に自動でPC再生するか（管理画面側の自動再生がOFFの場合は再生されません） |

**リクエスト例（最小）:**
```json
{
  "text": "こんにちは、読み上げテストです。"
}
```

**リクエスト例（全項目指定）:**
```json
{
  "text": "ビルドが完了しました。",
  "model": "irodori-tts-v5-mf",
  "voice": "none",
  "auto_play": true
}
```

#### レスポンス JSON（`202 Accepted`）
```json
{
  "job_id": "20261223T123045.123456-a1b2c3d4",
  "status": "queued",
  "job": {
    "id": "20261223T123045.123456-a1b2c3d4",
    "text": "こんにちは、読み上げテストです。",
    "model": "irodori-tts-v5-mf",
    "voice": "none",
    "auto_play": true,
    "status": "queued",
    "duration_ms": 0,
    "created_at": "2026-12-23T12:30:45.123456Z"
  }
}
```

#### エラーレスポンス
- `400 Bad Request`: JSON不正、`text` が空、または 4,000 文字超過
- `401 Unauthorized`: APIキー未指定、不正、または失効済み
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
本サーバーの死活確認エンドポイントです（認証不要・内部構成情報は返しません）。

```json
{
  "status": "ok"
}
```

---

### 送信例（curl）

```powershell
curl.exe -X POST http://127.0.0.1:8090/api/v1/speak `
  -H "Authorization: Bearer <発行したAPIキー>" `
  -H "Content-Type: application/json" `
  -d '{"text":"こんにちは、読み上げテストです。"}'
```

---

## Cloudflare Tunnel を使った外部公開（設定例）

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

```powershell
# 疎通確認（認証不要・カスタムルールで全パス制限している場合は X-API-Key を付与）
curl.exe https://tts.example.com/api/v1/health

# 音声生成＆自動再生テスト
curl.exe -X POST https://tts.example.com/api/v1/speak `
  -H "X-API-Key: <発行したAPIキー>" `
  -H "Content-Type: application/json" `
  -d '{"text":"Cloudflare Tunnel 経由のテストです。"}'
```

---

## セキュリティ・利用時の注意点

### 1. 公開範囲の制限（重要）
- **外部公開してよいのは受信API（`127.0.0.1:8090`）のみ** です。
- **管理コンソール（`127.0.0.1:8091`）および TTS バックエンド（例: `127.0.0.1:8080`）は認証なしのため、絶対に外部公開しないでください。**
- デフォルトは `127.0.0.1` 待ち受けです。LAN内の別端末から直接アクセスしたい場合のみ `--public-addr 0.0.0.0:8090` を明示指定してください（その場合、LAN内は平文HTTP通信になります）。

### 2. 通信経路とペイロードの扱い
- `POST /api/v1/speak` のテキスト（`text`）は JSON 平文で送信されます。インターネット経由で利用する場合は、**必ず HTTPS 終端（Cloudflare Tunnel 等のリバースプロキシ）または VPN 経由** で接続してください。
- Cloudflare Tunnel のようなプロキシ型サービスを利用する場合、仕組み上エッジサーバーで一時的に TLS が終端（復号）されます。プロキシ事業者を信頼境界から外したい場合は、Tailscale / WireGuard などのエンドツーエンド暗号化 VPN の利用を検討してください。

### 3. ローカル保存データと機密情報の取り扱い
- 受信したテキストは `data/app.db`（SQLite）、生成された音声は `data/audio/` 配下に **暗号化されず平文で保存** されます。また、自動再生ON時はスピーカーから音声として出力されます。
- **パスワード、APIキー、個人情報などの機密情報は送信しないでください。**
- 物理盗難や共有PCでの閲覧リスクを抑えるため、OS標準のディスク暗号化（BitLocker等）の有効化と、管理画面からの履歴保持件数（`max_history`）の適切な設定を推奨します。

### 4. APIキー管理とDoS対策
- 発行した APIキー（`ttsa_...`）は発行時の1回のみ表示され、DBには SHA-256 ハッシュのみ保存されます。漏洩した疑いがある場合は、管理画面から速やかに **失効（Revoke）** してください。
- 本アプリ側でもリクエストサイズ上限（1MB）・文字数上限（4,000文字）・キュー上限を設けていますが、外部公開時は Cloudflare WAF 等で **レート制限（Rate Limiting）** やヘッダ検証を併用すると、TTS バックエンドへの負荷攻撃をより確実に防げます。

---

## 免責事項

- 本ソフトウェアは「現状のまま（AS IS）」提供されます。特定の目的への適合性、完全性、安全性、継続的な動作を保証するものではありません。
- 本ソフトウェアの利用（外部公開時の設定不備、APIキーや送信テキストの漏洩、音声再生・CPU/GPU負荷による影響、生成データの消失等を含む）によって生じたいかなる損害についても、作者は一切の責任を負いません。自己の責任においてご利用ください。
- 別途利用する TTS サーバー（`irodori-cpu` 等）、音声合成モデル、および参照音声（ボイスデータ）の利用規約・ライセンス・権利関係については、それぞれの提供元の条件に従ってください。

---

## ライセンス

[MIT License](LICENSE) © 2026 AppleNectar
