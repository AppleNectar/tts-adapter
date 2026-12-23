# TTS Adapter (Windows Single Binary)

HTTPでテキストを受信し、別途稼働する `irodori-cpu` の OpenAI互換API（`/v1/audio/speech`）で音声に変換、生成されたWAVを自動再生＆履歴管理する Windows 向けシングルバイナリアプリです。

## 主な機能
- **外部受信 HTTP API (`127.0.0.1:8090`)**: サーバー発行の APIキー（`Authorization: Bearer <key>` または `X-API-Key`）が必須。デフォルトはローカル待ち受け（Cloudflare Tunnel 等のリバースプロキシ経由での公開を推奨）
- **管理コンソール (`127.0.0.1:8091`)**: バイナリ内蔵Web UI（履歴閲覧・検索・PC再再生・ブラウザ試聴・WAVダウンロード・削除・APIキー発行/失効・`irodori-cpu`疎通確認）
- **自動再生パイプライン**: 合成キュー → WAV保存 → WASAPI直列再生キュー（音量・ミュート・一時停止・スキップ・全停止・自動再生ON/OFF）
- **Windowsタスクトレイ常駐**: 単一 `.exe` で起動し、トレイメニューから管理画面オープン・自動再生切替・停止・終了を操作可能

## ビルド方法

```powershell
# タスクトレイ常駐版（コンソールウィンドウ非表示）
go build -ldflags="-s -w -H windowsgui" -o tts-adapter.exe ./cmd/tts-adapter

# デバッグ用（コンソールログ表示あり）
go build -o tts-adapter.exe ./cmd/tts-adapter
```

## 起動方法

1. 別途 `irodori-cpu` を起動しておきます（例）:
   ```powershell
   irodori-cpu serve irodori-tts-v5-mf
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
| `model` | `string` | 任意 | 管理画面の設定値（初期値: `irodori-tts-v5-mf`） | `irodori-cpu` に渡すモデル名 |
| `voice` | `string` | 任意 | 管理画面の設定値（初期値: `none`） | `irodori-cpu` に渡す Voice 指定 |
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
| `synthesizing` | `irodori-cpu` で音声合成中 |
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

## セキュリティ・利用時の注意点

### 1. 公開範囲の制限（重要）
- **外部公開してよいのは受信API（`127.0.0.1:8090`）のみ** です。
- **管理コンソール（`127.0.0.1:8091`）および `irodori-cpu`（`127.0.0.1:8080`）は認証なしのため、絶対に外部公開しないでください。**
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
- 本アプリ側でもリクエストサイズ上限（1MB）・文字数上限（4,000文字）・キュー上限を設けていますが、外部公開時は Cloudflare WAF 等で **レート制限（Rate Limiting）** やヘッダ検証を併用すると、CPU推論（`irodori-cpu`）への負荷攻撃をより確実に防げます。

---

## 免責事項

- 本ソフトウェアは「現状のまま（AS IS）」提供されます。特定の目的への適合性、完全性、安全性、継続的な動作を保証するものではありません。
- 本ソフトウェアの利用（外部公開時の設定不備、APIキーや送信テキストの漏洩、音声再生・CPU負荷による影響、生成データの消失等を含む）によって生じたいかなる損害についても、作者は一切の責任を負いません。自己の責任においてご利用ください。
- 別途利用する `irodori-cpu`、音声合成モデル、および参照音声（ボイスデータ）の利用規約・ライセンス・権利関係については、それぞれの提供元の条件に従ってください。

---

## ライセンス

[MIT License](LICENSE) © 2026 AppleNectar
