# Third-Party Licenses

`tts-adapter` 本体のソースコードおよび配布ドキュメントは [MIT License](../LICENSE) の下で提供されています。

配布バイナリ（`tts-adapter.exe`）には以下のサードパーティソフトウェアが同梱・静的リンクされており、それぞれ元のライセンス条件が適用されます：

| コンポーネント | 形態 | ライセンス | ライセンス全文・帰属表示 |
|---|---|---|---|
| [`irodori-cpu-windows`](https://github.com/AppleNectar/irodori-cpu-windows)（上流: [`nyosegawa/irodori-cpu`](https://github.com/nyosegawa/irodori-cpu)） | `tts-adapter.exe` 内に gzip 圧縮同梱し、実行時に `data/bin/irodori-cpu-windows.exe` へ展開して子プロセス実行 | Apache License 2.0 | [irodori-cpu-windows-LICENSE.txt](irodori-cpu-windows-LICENSE.txt) |
| Go 標準ライブラリおよび静的リンク済み Go 依存モジュール（`fyne.io/systray`, `ebitengine/oto/v3`, `golang.ngrok.com/ngrok/v2`, `gopxl/beep/v2`, `coder/websocket`, `modernc.org/sqlite` 等） | `tts-adapter.exe` へ静的リンク | Apache-2.0 / MIT / BSD-3-Clause / BSD-2-Clause / ISC / Public Domain | [GO_DEPENDENCIES.txt](GO_DEPENDENCIES.txt) |

## 補足

- 音声合成モデル（Irodori-TTS v5 シリーズ / Semantic-DACVAE）はバイナリには同梱されておらず、ユーザーが管理画面から明示的に取得する構成です。各モデルは MIT License で提供されていますが、本人の同意ない声の模倣やなりすまし等の倫理的利用制限があるため、利用前に各モデルカードを確認してください。
- `GO_DEPENDENCIES.txt` は `.\scripts\collect-go-licenses.ps1` で再生成できます（依存関係を変更した場合は再実行してください）。
