# codex-agents

`codex-agents` は、Codex CLI の session を folder 単位で探し、状態確認、rename、起動、detach、reattach、安全な writer 終了を行う local session manager です。

active writer が別の Codex CLI process に残る問題として、[openai/codex#38144](https://github.com/openai/codex/issues/38144) の recovery scenario も対象にしています。

## Installation

前提条件は macOS または Linux と、`PATH` から実行できる対応版 Codex CLI です。対応 version は [compatibility policy](docs/compatibility.md) を確認してください。

Go からインストールする場合は、次を実行します。

```sh
go install github.com/tingtt/codex-agents/cmd/codex-agents@latest
codex-agents --version
```

[Releases](https://github.com/tingtt/codex-agents/releases) では、macOS / Linux と amd64 / arm64 の組み合わせに対応する実行ファイルも配布します。OS と architecture に合うファイルを取得し、実行権限を付けて `PATH` 上へ配置します。

```sh
chmod +x codex-agents_OS_ARCH
install -m 0755 codex-agents_OS_ARCH /usr/local/bin/codex-agents
codex-agents --version
```

source から検証する場合は Go 1.25、Task、Staticcheck を用意し、`task verify` を実行します。

## Usage

session を探したい project directory で起動します。

```sh
cd /path/to/project
codex-agents
```

| 入力 | 一覧での作用 |
| --- | --- |
| `↑` / `↓`、`j` / `k` | session を移動する。 |
| `Enter` | writer がない session を起動するか、detach 済みの managed session へ reattach する。 |
| `Ctrl+A` | current folder と全 folder の表示を切り替える。 |
| `Ctrl+R` | 選択 session の名前を変更する。 |
| `/` | 名前、preview、thread ID、folder を検索する。 |
| `R` | catalog と runtime 状態を再取得する。 |
| `Ctrl+X` | close 可能な writer の影響確認を開く。確認中の 2 回目の `Ctrl+X` だけが `SIGTERM` を送る。 |
| `Esc` | 一覧 client を終了する。managed Codex process は終了しない。 |

Codex 画面では `Ctrl+]` で process を終了せずに一覧へ detach します。同じ row を `Enter` すると同じ画面へ reattach します。

## Status legend

Agent と Writer は別の観測軸です。

| 表示 | 意味 |
| --- | --- |
| Agent `Working` | turn の実行を確認できる。 |
| Agent `Needs input` | approval または user input 待ちを確認できる。 |
| Agent `Idle` | 実行中 turn がないと判断できる。 |
| Agent `Error` | latest turn または owner app-server が error を報告している。 |
| Agent `Unknown` | 判断に必要な evidence が不足している。 |
| Writer `None` | writer lock が取得可能で、新しい managed CLI を起動できる。 |
| Writer `Managed` | `codex-agents` supervisor が PTY を所有している。 |
| Writer `CLI` | 外部の直接起動 Codex CLI が writer を所有している。 |
| Writer `Shared` | Desktop、VS Code、app-server などの shared process が writer を所有している。 |
| Writer `Unknown` | owner identity または lock layout を安全に検証できない。 |

`~` で始まる Agent 表示は persisted turn と writer からの derived evidence、`?` は evidence 不足を示します。

## Recovery

- managed session から一覧へ戻る場合は `Ctrl+]` を使う。terminal window や client が閉じても supervisor は PTY output を drain し続ける。
- Codex CLI 自身が終了した場合は一覧へ戻り、`Managed` 表示が消える。消えない場合は `R` で再取得する。
- app-server 接続が切れた場合は request 単位で再接続する。一覧の warning が残る場合は Codex CLI の対応 version と `codex --version` を確認する。
- close が 5 秒で timeout した場合は自動 force しない。確認画面の `F` で force 境界を確認し、もう一度 `F` を押した場合だけ再検証後に `SIGKILL` を送る。
- daemon が異常終了した場合は child guard が managed CLI へ `SIGTERM` を送る。v1 は daemon 再起動後の PTY 復元を保証しないため、catalog を再取得して session を開き直す。
- terminal 表示が壊れたまま process が終了した場合は shell で `reset` を実行する。

## Security boundary

- session metadata は stable Codex app-server API から読む。SQLite と rollout JSONL は直接変更しない。
- writer lock は read-only evidence として扱い、削除も書き換えもしない。
- shared app-server、Codex Desktop、VS Code、unknown owner は close しない。
- close 前に owner 分類、PID、起動時刻、UID、command、全 writer lock を表示し、signal 直前に完全再検証する。
- `SIGTERM` timeout 後に自動 `SIGKILL` を送らない。
- supervisor socket と state file は current user だけが利用できる permission と peer UID 検証を要求する。
- prompt、response、approval、raw terminal output は disk へ保存しない。

## Known limitations

- v1 は macOS と Linux のみを対象とし、Windows をサポートしない。
- 1 managed process に同時 attach できる read/write client は 1 件だけである。
- external Direct CLI の PTY へ attach できない。安全に close してから managed CLI として開き直す。
- daemon restart 後の PTY 復元を保証しない。
- writer ownership は private lock layout の read-only observation に依存する。未知の layout は `Unknown` として操作を無効化する。
- enhanced keyboard protocol は無効化し、承認済みの legacy `Ctrl+]` detach を維持する。

設計と検証境界は [DesignDoc](DesignDoc.md)、実装 evidence は [ImplementationPlan](ImplementationPlan.md)、release 判断は [release checklist](docs/release-checklist.ja.md) を参照してください。
