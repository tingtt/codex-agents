# M8 Safe Writer Close レビュー手順

M8 の実装と自動検証は完了し、2026-08-31 の user review で close capability の有効化が承認されました。現在の実行ファイルでは、以下の確認境界を通過した場合だけ `Ctrl+X` が process を終了します。

この文書は、承認された確認画面と破壊操作の境界を記録します。

## 確認画面

close 可能な `Managed` または `CLI` の row で最初の `Ctrl+X` を押すと、次の形式の確認画面へ遷移します。この入力では signal を送信しません。

```text
Close writer confirmation

Category: managedCLI
PID: 12345  Start time: 1788123456789  UID: 501
Command: codex resume 123e4567-e89b-12d3-a456-426614174000

Affected sessions:
- parent session  [working]  123e4567-e89b-12d3-a456-426614174000
- forked session  [idle]     223e4567-e89b-12d3-a456-426614174000

WARNING: one or more affected sessions are Working.

Ctrl+X send SIGTERM  R revalidate  Esc cancel
```

確認対象は次のとおりです。

- owner の分類、PID、起動時刻、UID が表示される。
- 実行 command の要約が表示される。
- 同じ process が writer lock を保持する全 session と、それぞれの Agent 状態が表示される。
- `Working` が 1 件でも含まれる場合は追加 warning が表示される。
- `Shared`、owner 不明、証拠不足の row では確認画面を開かず、close できない理由が表示される。

## 破壊操作の境界

入力ごとの作用は次のとおりです。

| 状態 | 入力 | 作用 |
| --- | --- | --- |
| 一覧 | 最初の `Ctrl+X` | 確認画面を開く。signal は送らない。 |
| close 確認 | 2 回目の `Ctrl+X` | 全 impact token を再観測し、完全一致した場合だけ `SIGTERM` を送る。 |
| close 確認 | `Esc` | close を破棄して一覧へ戻る。 |
| close 確認 | `R` | 古い確認を破棄し、一覧を再取得する。 |
| `SIGTERM` timeout 後 | 最初の `F` | force 確認画面を開く。`SIGKILL` は送らない。 |
| force 確認 | 2 回目の `F` | 全 impact token を再観測し、完全一致した場合だけ `SIGKILL` を送る。 |

signal の送信直前には、分類、PID、起動時刻、UID、実行ファイル、command、全 writer lock を再観測します。1 項目でも変化した場合は signal を送らず、最新状態での再確認を求めます。

`SIGTERM` 後は最大 5 秒間、process の消滅と全 lock の解放を待ちます。timeout しても `SIGKILL` へ自動移行しません。また、終了直後に別 owner が lock を取得した場合は成功と報告しません。

## 承認時に確認する項目

- 最初の `Ctrl+X` と最初の `F` が、情報表示だけの非破壊操作だと理解できるか。
- 実際に signal を送る入力が、確認画面内に明示されているか。
- 1 process が複数 session へ影響する場合に、影響範囲を判断できるか。
- `Working` warning が、作業中の session を閉じるリスクとして十分に目立つか。
- graceful close と force close が、独立した確認段階として区別できるか。

表現または境界を変更する場合は、close capability を再び無効化してからこの記録と実装を更新します。

## 自動検証の範囲

- snapshot の分類、PID、起動時刻、UID、実行ファイル、command、impact set のいずれかが変化すると signal は 0 件になる。
- signal 対象は dedicated helper process に限定し、実際の Codex process は終了しない。
- managed process は supervisor の PTY lifecycle、external Direct CLI は OS signal adapter を通る。
- `SIGTERM` timeout 後も helper は生存し、明示的な force 再確認後だけ `SIGKILL` が送られる。
- 別 owner への lock ownership transition は成功扱いにならない。
- macOS と Linux の通常、race、integration、e2e suite が通過する。
