# TTS Adapter Cloudflare Workers リレー（上級者向け・CLI 構築）

`tts-adapter` の標準の外部連携はアプリ内蔵の **ngrok**（[`docs/ngrok-guide.md`](../../docs/ngrok-guide.md)）ですが、**Cloudflare エッジ側での `X-API-Key` 事前遮断・レート制限** や **1日 10 万リクエストの無料枠** を使いたい上級者向けに、ご自身の Cloudflare アカウントへ CLI でデプロイできるリレー Worker を同梱しています。

- **無料枠対応**: SQLite バックエンドの Durable Objects + WebSocket Hibernation により、Workers Free Plan で利用できます。
- **E2E 暗号化透過**: `POST /api/v1/speak` の暗号文をそのまま転送するため、Cloudflare 側で本文が復号されることはありません。
- **エッジ事前遮断（動的ハッシュ同期）**: `tts-adapter` が接続時に有効 API キーの SHA-256 ハッシュ一覧を自動同期し、不正な API キー・許可外パス・64 KiB 超ボディ・過剰リクエストをエッジで即座に遮断します。

## デプロイ手順（Wrangler CLI）

※ リリース ZIP（`tts-adapter-windows-amd64.zip`）を展開した `tts-adapter/relay/cloudflare-worker/` フォルダがそのまま使えます（リポジトリの clone は不要です）。

1. `tts-adapter` 管理画面の **「設定・接続」** タブ → **「上級者向け：Cloudflare Workers 自前リレー」** を開き、**「トークン自動生成＆コピー」** で `RELAY_TOKEN` を生成します。
2. Node.js（v20 以上）がインストールされた環境で、展開した `tts-adapter` フォルダから以下を実行し、プロンプトに手順 1 の `RELAY_TOKEN` を入力してデプロイします：

```bash
cd relay/cloudflare-worker
npm install
npx wrangler login
npx wrangler secret put RELAY_TOKEN
npm run deploy
```

3. デプロイ完了時に表示された URL（例: `https://tts-adapter-relay.<subdomain>.workers.dev`）を、`tts-adapter` 管理画面の **「リレー URL」** 欄へ入力し、**「保存して接続」** をクリックします。

※ デプロイ直後に `RELAY_TOKEN` を未設定のままにすると、セキュリティ保護（Fail-Closed）のため接続は `503` で拒否されます。必ず `RELAY_TOKEN`（16 文字以上、推奨 32 バイト以上のランダム値）を設定してください。

## テスト実行（Node.js 20+）

```bash
cd relay/cloudflare-worker
npm test
```
