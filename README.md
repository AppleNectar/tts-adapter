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
リクエストボディの上限は **1MB** です。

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
    "api_key_id": "20261223T120000.000000-11223344",
    "source_label": "OBS通知",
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
- `400 Bad Request`: JSON不正、または `text` が空
- `401 Unauthorized`: APIキー未指定、不正、または失効済み
- `500 Internal Server Error`: サーバー内部エラー

```json
{
  "error": "invalid or revoked API key"
}
```

---

### `GET /api/v1/jobs/{id}`
指定した `job_id` の生成・再生ステータスを取得します。

#### `status` の値
| 値 | 意味 |
|---|---|
| `queued` | 合成キューで待機中 |
| `synthesizing` | `irodori-cpu` で音声合成中 |
| `ready` | 合成・保存完了（再生待ち、または自動再生OFF） |
| `playing` | PCスピーカーで再生中 |
| `played` | 再生完了 |
| `failed` | 合成失敗（`error_message` に詳細） |

---

### `GET /api/v1/health`
本サーバーと `irodori-cpu` の疎通状態を返します（認証不要）。

```json
{
  "status": "ok",
  "irodori": {
    "base_url": "http://127.0.0.1:8080",
    "reachable": true,
    "status_code": 200,
    "latency_ms": 2,
    "models": ["irodori-tts-v5-mf"],
    "detail": "OK"
  }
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
