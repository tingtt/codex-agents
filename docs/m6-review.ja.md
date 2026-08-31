# M6 実機確認手順

この手順では、実 Codex CLI を `codex-agents` の supervisor 配下で再開し、一覧への detach、同じ PTY への reattach、`/exit` 後の復帰を確認する。

会話本文や terminal の画面内容は記録しなくてよい。確認結果だけを共有する。

## 事前条件

- `codex --version` が `0.147.0` 以上である。
- Go 1.25 以上を利用できる。
- 現在のフォルダに、再開して問題ない既存 Codex session がある。
- 別 terminal の Codex が対象 session を開いていない。

## ビルドと起動

repository root で次を実行する。

```sh
go build -o /private/tmp/codex-agents-m6 ./cmd/codex-agents
CODEX_AGENTS_RUNTIME_DIR=/private/tmp/codex-agents-m6-runtime /private/tmp/codex-agents-m6
```

一覧が表示されたら、次を確認する。

1. 起動したフォルダと完全一致する session が表示される。
2. `Ctrl+A` で全フォルダ表示へ切り替わり、もう一度押すと現在のフォルダへ戻る。
3. 対象 row の Writer が `None` である。`Unknown` の場合は `Enter` を押さず、表示された理由を報告する。

## Open、detach、reattach

1. Writer が `None` の session を選択して `Enter` を押す。
2. 実 Codex の画面が表示され、通常のキー入力と terminal resize が反映されることを確認する。
3. `Ctrl+]` を一度押し、約 250 ms 後に一覧へ戻ることを確認する。
4. 対象 row が `Managed` と表示され、同じ row に focus が残ることを確認する。
5. `Enter` を押し、detach 前と同じ画面状態へ reattach できることを確認する。
6. 必要なら `Ctrl+]` を素早く二度押しし、detach せず literal の `Ctrl+]` が 1 回だけ Codex 側へ渡ることを確認する。

## `/exit` 後の復帰

1. reattach 中の Codex で `/exit` を実行する。
2. process 終了後、自動的に session 一覧へ戻ることを確認する。
3. 対象 row が `Managed` のまま残っていないことを確認する。
4. `Esc` で `codex-agents` を終了する。

## 報告する結果

- `Ctrl+]` で一覧へ戻れたか。
- 同じ row から同じ画面へ reattach できたか。
- `/exit` 後に一覧へ戻り、`Managed` 表示が消えたか。
- 画面崩れ、入力不能、意図しない session 起動がなかったか。

いずれかが失敗した場合は M7 へ進まず、M6 の terminal または lifecycle 実装へ戻る。
