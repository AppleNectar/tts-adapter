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

## 外部からの送信例

管理画面の「APIキー管理」タブでキーを発行後、以下のように送信します：

```powershell
curl.exe -X POST http://127.0.0.1:8090/api/v1/speak `
  -H "Authorization: Bearer <発行したAPIキー>" `
  -H "Content-Type: application/json" `
  -d '{"text":"こんにちは、読み上げテストです。"}'
```
