# DesignDoc: codex-agents

**Document Status:** Draft
**Development Status:** TBD

## Abstract/Summary

`codex-agents` は、フォルダごとの Codex CLI セッションを 1 つの TUI から一覧、再開、attach、detach、rename、状態確認できる standalone CLI である。local supervisor が Codex CLI の PTY と process lifecycle を所有し、一覧へ戻った後も agent を動作させるとともに、外部 process が残した active writer から安全に復旧できるようにする。

### User-Facing Operations

| 操作 | 既定の入力 | 成功時の結果 | 実行できない主な条件 |
| --- | --- | --- | --- |
| セッション一覧 | `codex-agents` | 現在のフォルダのセッションを状態順に表示する | 必須 app-server API を利用できない |
| 全フォルダ表示 | `Ctrl+A` | `cwd` ごとに全セッションを表示する | なし |
| セッションを開く | `Enter` | 対象の `cwd` で managed Codex CLI を起動して attach する | external active writer が存在する |
| managed session へ再接続 | `Enter` | detach 済みの Codex CLI へ attach する | 別 client が attach 中である |
| 一覧へ戻る | `Ctrl+]` | Codex CLI を終了せず detach して一覧を再表示する | session が managed process ではない |
| rename | `Ctrl+R` | 一覧上で入力した名前を保存する | `thread/name/set` を利用できない |
| writer を閉じる | `Ctrl+X`、確認後に再度 `Ctrl+X` | writer を所有する managed または直接起動の Codex CLI を終了する | shared app-server、所有者不明、再検証失敗 |
| 検索 | `/` | 名前、preview、thread ID、`cwd` を絞り込む | なし |
| 再取得 | `R` | セッションと runtime 状態を即時再取得する | なし |

### Status Model

| 表示軸 | 状態 | 意味 |
| --- | --- | --- |
| Agent | `Working` | turn が実行中である |
| Agent | `Needs input` | approval または user input を待っている |
| Agent | `Idle` | thread は読み込まれているが turn は実行中ではない |
| Agent | `Error` | system error または failed turn が観測された |
| Agent | `Unknown` | 動作状態を確定できる情報がない |
| Writer | `None` | thread writer lock は保持されていない |
| Writer | `Managed` | local supervisor 配下の Codex CLI が writer を保持し、attach できる |
| Writer | `CLI` | tool の管理外で直接起動された Codex CLI が writer を保持している |
| Writer | `Shared` | shared app-server または統合環境が writer を保持している |
| Writer | `Unknown` | lock は保持されているが所有プロセスを安全に分類できない |

### v1 Compatibility Target

| 対象 | v1 の範囲 |
| --- | --- |
| Platform | macOS と Linux |
| Codex CLI | `0.147.0` 以降。release ごとに最古対象と最新 stable を検証する |
| App-server API | `initialize`、`thread/list`、`thread/read`、`thread/turns/list`、`thread/name/set` の stable surface |
| Runtime integration | POSIX PTY、Unix domain socket、version-specific writer lock adapter |
| Attachment | managed session ごとに read/write client 1 件 |

### Related Documents

- [Manage multiple agents with agent view](https://code.claude.com/docs/en/agent-view)
- [Manage Claude Code sessions](https://code.claude.com/docs/en/sessions)
- [openai/codex Issue #38144](https://github.com/openai/codex/issues/38144)
- [Codex app-server README](https://github.com/openai/codex/blob/main/codex-rs/app-server/README.md)
- [Codex app-server Thread data](https://github.com/openai/codex/blob/main/codex-rs/app-server-protocol/src/protocol/v2/thread_data.rs)
- [Codex thread writer lock](https://github.com/openai/codex/blob/main/codex-rs/thread-store/src/local/writer_lock.rs)
- [creack/pty](https://github.com/creack/pty)
- [rcarmo/go-te](https://github.com/rcarmo/go-te)

## Background

Codex CLI のセッションが複数のフォルダや terminal に分散すると、どの session が動作中か、どの session を再開すべきかを一覧から判断しにくい。標準の resume picker で過去 session を選択できても、フォルダ単位の把握、一覧上での rename、外部プロセスを含む runtime 状態の確認、writer が残った session の復旧を一続きには行えない。

openai/codex Issue #38144 では、`/fork` 後に親 thread が app-server 内へ読み込まれたまま残り、親の writer lock が解放されないため、別 terminal からの `codex resume` が `already has an active writer` で失敗する事象が報告されている。同じプロセスが fork 前後の複数 thread の writer を保持する場合や、長時間動作する shared app-server が複数 thread の writer を保持する場合もある。

Codex app-server は保存済み thread の一覧、`cwd`、名前、runtime status、rename API を提供している。ただし、`ThreadStatus` は app-server が認識する loaded thread の状態であり、別の Codex CLI プロセスが保持する writer の所有関係を表すものではない。現行の `thread/unsubscribe` も、最後の subscriber が離れた thread を即時終了せず、activity のない状態が 30 分続くまで読み込んだまま保持する。さらに、writer lock の配置と OS process との対応付けは公開 app-server contract ではないため、対応できない Codex version では破壊的操作を無効化する必要がある。

一覧から `codex resume` を foreground child process として実行するだけでは、一覧へ戻るために Codex CLI 自体を終了する必要があり、実行中の agent を維持できない。process を動かしたまま一覧へ戻り、同じ interactive session へ再接続するには、Codex CLI の PTY を terminal から独立して保持する supervisor が必要になる。

## Goals

- 現在のフォルダに属する Codex session を、名前と最終更新時刻を含む一覧から選択できるようにする。
- 全フォルダの session を `cwd` ごとに把握できるようにする。
- 選択した session を、その session の `cwd` で再開できるようにする。
- 再開した Codex CLI を終了せずに detach し、一覧へ戻れるようにする。
- detach 後も agent の実行と terminal output の収集を継続できるようにする。
- detach 済みの managed session へ一覧から再度 attach できるようにする。
- session の名前を一覧から変更できるようにする。
- agent の動作状態と active writer の有無を区別して表示する。
- active writer の所有者と終了による影響範囲を確認できるようにする。
- 選択した session の復旧に必要な Codex CLI プロセスだけを、安全性の再検証後に終了できるようにする。
- Codex の内部状態を直接書き換えず、session transcript と metadata を保全する。
- 一覧 TUI を閉じても managed session が存在する間は local supervisor を維持する。
- macOS と Linux で同じ user-facing operation と安全性保証を提供する。

## Lower-Priority Goals

- Windows で writer owner の検出と process 終了を提供する。
- Git repository root や worktree の関係を使った追加の group 表示を提供する。
- app-server が公開する将来の unload または ownership transfer API へ close 処理を移行する。
- 複数 client から同じ managed session を read-only で同時観測できるようにする。
- supervisor restart 後に既存 PTY を復元できるようにする。
- JSON 出力を提供し、status bar や他の TUI から利用できるようにする。

## Non-Goals

- 一覧から新しい Codex task を dispatch すること。
- 一覧画面から detached session へ prompt や approval response を inline 送信すること。
- tool の管理外で既に起動している Codex CLI の terminal へ attach すること。
- Codex Desktop、VS Code、shared app-server を既定操作で終了すること。
- Codex の SQLite database、rollout JSONL、writer lock file を直接更新または削除すること。
- Codex CLI 本体へ組み込む patch や fork を維持すること。
- 複数 machine 間で session を同期または移送すること。

## Proposed Design

`codex-agents` は Go 1.25 で実装し、Bubble Tea の TUI client と local supervisor daemon に分割する。supervisor が managed Codex CLI の process、PTY、virtual terminal state を所有し、stable app-server API を session metadata の source of truth として利用する。tool 管理外の active writer は OS 別の read-only runtime adapter で補完する。

### UX Design

#### Session Overview

起動時は process の current working directory と完全一致する session だけを表示する。`Ctrl+A` で全フォルダ表示へ切り替えると、session を保存された `cwd` ごとに group 化し、group 内を対応が必要な状態、実行中、更新時刻の順に並べる。

各 session row は、判断に必要な情報を次の順で表示する。

| 情報 | 表示内容 | 目的 |
| --- | --- | --- |
| Agent state | `Working`、`Needs input`、`Idle`、`Error`、`Unknown` | agent への対応が必要か判断する |
| Writer state | `None`、`Managed`、`CLI`、`Shared`、`Unknown` | attach、resume、close の可否を判断する |
| Session label | name。未設定なら preview | session を識別する |
| Updated | 最終更新からの相対時間 | 最近の session を見つける |
| Context | branch と短縮 thread ID | 同名 session を区別する |

名前や preview のない session も一覧から除外しない。表示 label の fallback は、name、preview、thread ID の順とする。同じ名前を持つ session は Codex の contract 上許可されるため、短縮 thread ID を常に確認可能にする。

`cwd` は path を文字列として clean するが、symbolic link を実体 path へ変換しない。session が記録した実行 context を維持し、異なる worktree や symbolic-link path を暗黙に統合しないためである。

#### Status Feedback

Agent state と Writer state は別の column とし、一方から他方を推測して同じ status へまとめない。特に `Idle / Managed` は再 attach 可能な detached process、`Idle / CLI` は agent は動作していないが resume を妨げる外部 writer として区別する。

Agent state には evidence level を持たせる。

| Evidence level | UI 表現 | 判定元 |
| --- | --- | --- |
| Authoritative | 通常表示 | 接続先 app-server 自身が所有する loaded thread の `ThreadStatus` と notification |
| Derived | `~` を付ける | 保存済み turn status、active writer、更新時刻の組み合わせ |
| Unknown | `?` を付ける | 状態を確定できる evidence がない |

`notLoaded` は agent の停止を意味しない。別 process が thread を読み込んでいる可能性があるため、writer と保存済み turn を確認してから `Idle`、`Working`、`Unknown` のいずれかへ reduce する。

isolated app-server が返す `ThreadStatus` は、その app-server process 内での loaded state だけを表す。supervisor 配下の Codex CLI や external CLI が所有する thread では、`notLoaded` を Authoritative evidence として使用しない。

一覧は supervisor notification で managed process の状態を即時更新する。外部 runtime facts は 1 秒ごと、session catalog は 5 秒ごとに再取得する。rename、detach、process 終了後は定期更新を待たずに即時再取得する。

#### Open and Attach Session

`Enter` の挙動は Writer state によって決定する。

| Writer state | `Enter` の挙動 |
| --- | --- |
| `None` | supervisor が対象の `cwd` で `codex resume <thread-id>` を PTY 内に起動し、その terminal stream へ attach する |
| `Managed`、detached | 既存 PTY の current screen を復元し、live stream へ attach する |
| `Managed`、attached | attach 中の client を表示し、v1 では二重 attach を拒否する |
| `CLI` | external active writer の close 導線を表示する |
| `Shared` または `Unknown` | attach も resume も行わず、操作できない理由を表示する |

external writer の close と managed process の起動は 1 操作に統合しない。process 終了の影響を user が確認した後に、改めて `Enter` で supervisor 配下へ再開する。

#### Detach and Return to Overview

attached session で `Ctrl+]` を押すと、TUI client は key sequence を Codex CLI へ転送せず、supervisor へ detach を要求する。supervisor は PTY と child process を保持したまま client の stream subscription だけを解除し、TUI client は terminal mode を復元して一覧を再表示する。

detach 後も supervisor は PTY output を継続して drain し、agent が terminal backpressure で停止しないようにする。一覧へ戻った直後は catalog と writer state を再取得し、detach した managed process に対応する row へ focus を戻す。

Codex CLI 内で `/exit` または `/quit` を実行した場合は、PTY の EOF と child process exit を検出して自動的に一覧へ戻る。この経路では Writer state が `None` になるまで確認し、lock が残っている場合は終了成功として扱わない。

`Ctrl+]` は default detach key とし、設定で変更可能にする。client は最初の `Ctrl+]` を最大 250 ms 保留し、単独なら detach、時間内にもう一度押された場合は literal `Ctrl+]` を 1 回だけ child へ転送する。保留時間は terminal input の latency として許容できる固定値にし、通常の key は遅延させない。

Codex CLI 内の `/fork` などで writer の thread ID が変化した場合、supervisor は child PID が保持する writer lock set を更新する。直接の `forkedFromId`、同じ session tree、更新時刻の順で primary row を決定し、曖昧な場合は process に紐づく全 row を表示して自動選択しない。

#### Rename Session

`Ctrl+R` は選択 row を inline edit 状態へ切り替える。確定時に `thread/name/set` を呼び、成功 response を受け取ってから表示名を更新する。失敗時は以前の名前を維持し、再試行できる error を表示する。

空文字による name の解除は Codex API の contract が明確な場合だけ提供する。name の uniqueness は tool 側で追加保証せず、同名 session は thread ID と更新時刻で区別する。

#### Close Active Writer

`Ctrl+X` は process を直ちに終了せず、writer owner と影響 session を表示する confirmation state へ遷移する。confirmation 中に再度 `Ctrl+X` を押した場合だけ、managed process は supervisor 経由で、external Direct CLI は検証済み PID へ `SIGTERM` を送る。

confirmation には次を表示する。

- PID、process 起動時刻、実行 command の要約。
- process が writer を保持する全 session。
- 各 session の Agent state。
- Working session が含まれる場合の追加 warning。
- managed、external Direct CLI、shared app-server、unknown owner の分類。
- shared app-server または unknown owner のため close できない理由。

confirmation 表示後に writer owner、PID の起動時刻、実行 command、影響 session のいずれかが変化した場合は終了を中止し、最新状態での再確認を求める。これにより PID reuse と確認後の対象変化を防ぐ。

`SIGTERM` 後は最大 5 秒間、process 終了と全 writer lock の解放を観測する。timeout した場合は自動で `SIGKILL` へ進まず、未終了であることを表示する。強制終了は confirmation 内の独立した `F` 操作として提供し、再度 process identity を検証する。

#### Interaction Map

| Input | Overview | Attached session | Rename | Close confirmation |
| --- | --- | --- | --- | --- |
| `↑` / `↓` | session を移動する | child へ転送する | cursor を移動する | 影響 session を scroll する |
| `Enter` | session を open または attach する | child へ転送する | rename を確定する | 何もしない |
| `Esc` | TUI client を終了する | child へ転送する | rename を破棄する | close を破棄する |
| `Ctrl+]` | 何もしない | detach して一覧へ戻る | 文字として入力する | 何もしない |
| `Ctrl+A` | current / all folders を切り替える | child へ転送する | 何もしない | 何もしない |
| `Ctrl+R` | rename を開始する | child へ転送する | 何もしない | 何もしない |
| `Ctrl+X` | close confirmation を開く | child へ転送する | 何もしない | `SIGTERM` を送る |
| `/` | 検索を開始する | child へ転送する | 文字として入力する | 何もしない |
| `R` | 即時再取得する | child へ転送する | 文字として入力する | 状態を再検証する |
| `F` | 何もしない | child へ転送する | 文字として入力する | timeout 後の強制終了を確認する |

### Implementation Design

#### Landscape

```mermaid
C4Context
    title codex-agents landscape
    Person(user, "Developer", "複数の Codex session を管理する")
    System(manager, "codex-agents", "Go で session の一覧、attach、detach、runtime 検証を提供する")
    System_Ext(codex, "Codex CLI and app-server", "Rust / JSON-RPC で thread metadata と session 実行を提供する")
    System_Ext(os, "Operating System", "macOS または Linux の process、file lock、signal を提供する")
    SystemDb_Ext(store, "Codex local state", "SQLite と JSONL で thread metadata と transcript を保存する")

    Rel(user, manager, "一覧、rename、attach、detach、close を操作する")
    Rel(manager, codex, "thread API を呼び、PTY 内で resume process を管理する")
    Rel(codex, store, "session state を読み書きする")
    Rel(os, manager, "process と lock の観測結果を返す")
    Rel(manager, os, "検証済み PID へ signal を送る")
```

`codex-agents` は Codex local state を直接更新しない。保存済み情報は app-server 経由で読み書きし、supervisor が managed Codex CLI の process と PTY を所有する。OS adapter は external writer ownership の観測と検証済み process への signal に限定する。

#### Runtime Containers

```mermaid
C4Container
    title codex-agents runtime containers
    Person(user, "Developer", "session を操作する")
    System_Boundary(manager, "codex-agents") {
        Container(client, "TUI Client", "Go / Bubble Tea", "一覧と attached terminal を描画する")
        Container(daemon, "Supervisor Daemon", "Go / Unix domain socket", "Codex process、PTY、client 接続を管理する")
        ContainerDb(registry, "Runtime Registry", "Memory and atomic state file", "managed process identity と thread binding を保持する")
    }
    System_Ext(codex, "Codex CLI", "POSIX PTY 上で session を実行する")
    System_Ext(appserver, "Codex app-server", "JSON-RPC で thread metadata を提供する")

    Rel(user, client, "一覧と terminal を操作する")
    Rel(client, daemon, "command、screen snapshot、terminal delta")
    Rel(daemon, registry, "process と binding を更新する")
    Rel(daemon, codex, "PTY I/O、resize、signal")
    Rel(daemon, appserver, "list、read、rename、notification")
```

#### Component Responsibilities

| Component | Responsibility | Boundary |
| --- | --- | --- |
| `TUIClient` | focus、filter、confirmation、attached terminal、feedback を管理する | Codex process と PTY を所有しない |
| `SupervisorDaemon` | client 接続、managed process lifecycle、event 配信を管理する | detached session が存在する間は終了しない |
| `PTYBroker` | PTY の作成、継続 drain、virtual terminal state、attach / detach、resize を扱う | session transcript を永続化しない |
| `ManagedProcessRegistry` | PID、start time、PTY、attach owner、thread binding、writer lock set を保持する | process identity 以外の Codex metadata を source of truth にしない |
| `AppServerClient` | app-server の起動または接続、handshake、pagination、rename を扱う | JSON-RPC schema 差分を UI へ漏らさない |
| `SessionCatalog` | thread metadata を `Session` model へ正規化し、`cwd` で group 化する | runtime owner を推測しない |
| `RuntimeProbe` | external writer lock、owner PID、process identity、保存済み turn facts を観測する | local state を変更しない |
| `SessionStateReducer` | metadata と runtime facts から Agent / Writer state と evidence level を決定する | process 終了を行わない |
| `ProcessController` | impact snapshot の再検証、signal、終了確認を行う | 検証できない process を終了しない |
| `CodexLauncher` | session の `cwd` と新しい PTY で `codex resume` を起動する | external active writer がある session を起動しない |

#### Supervisor Lifecycle

TUI client は current user だけが接続できる Unix domain socket を使う。socket が存在しない場合は supervisor daemon を起動し、ready handshake の完了後に接続する。socket file は `0600` とし、daemon は peer credential の UID が自身と一致することを検証する。

supervisor は client が 0 件になっても managed process が 1 件以上あれば存続する。managed process と client がともに 0 件になった後、設定された idle timeout を経て終了する。TUI client の crash、terminal close、`Esc` による一覧終了はいずれも managed Codex CLI を終了させない。

daemon 自体の異常終了で writer process だけが孤立しないよう、child lifecycle を daemon の生存へ結び付ける。Linux では parent-death signal、macOS では専用 monitor process を利用し、daemon の予期しない消滅を検出した child に `SIGTERM` を送る。これは detach では発動せず、daemon failure の fail-safe に限定する。v1 では daemon restart 後の PTY 復元を保証しない。

runtime registry は PID、process start time、thread binding、PTY identity、attach owner だけを atomic state file に保存する。prompt、response、approval、raw terminal output は保存しない。再起動時は残存 entry を process identity と writer lock で検証し、PTY を復元できない entry を `Managed` として再登録しない。

#### PTY Attach and Detach

supervisor は managed process ごとに PTY master を所有し、client の有無にかかわらず output を継続して読み取る。`PTYBroker` は alternate screen、cursor、色、resize を扱える virtual terminal parser へ output を適用し、current screen と上限付き scrollback を memory 上に保持する。attach 時は current screen snapshot を送ってから live delta へ切り替え、未接続期間の raw byte stream を無制限に replay しない。

`PTYBroker` は virtual terminal implementation を interface の背後へ隔離する。採用 implementation は Codex TUI の alternate screen、UTF-8、true color、cursor、erase、OSC title、resize を再現し、screen snapshot と live delta の連続性を fixture test で証明できるものに限定する。最初の候補は `go-te` とし、実 Codex TUI を用いた feasibility gate を通過するまで dependency を確定しない。

v1 の read/write attachment は 1 session あたり 1 client に限定する。attach handshake は terminal size を含み、以後の resize を PTY へ転送する。detach は client の input/output subscription と attach ownership だけを解除し、PTY、child process、virtual terminal state は維持する。PTY EOF または child exit を受けた場合は attachment を閉じ、一覧へ戻す `processExited` event を client へ送る。

supervisor は managed PID が保持する writer lock set を定期的に照合し、`/fork` などによる thread binding の変化を registry と一覧へ通知する。PID と process start time が一致しない entry は再利用 PID とみなし、attach と signal を拒否する。

#### Supervisor Protocol

client と supervisor の protocol は Unix stream 上の versioned binary framing を使用する。各 frame は 4-byte big-endian payload length、1-byte frame kind、payload で構成し、frame size は 8 MiB を上限とする。control frame の payload は UTF-8 JSON、terminal input / output frame の payload は raw bytes とし、terminal data の base64 encode を避ける。接続直後の control handshake で protocol major version、client identity、terminal capability を交換し、major version が異なる接続は拒否する。

| Message | Direction | Contract |
| --- | --- | --- |
| `listSubscribe` | Client → Supervisor | catalog と runtime event の subscription を開始する |
| `startAndAttach` | Client → Supervisor | thread ID、`cwd`、terminal size を渡し、start reservation を取得してから process を 1 回だけ起動する |
| `attach` | Client → Supervisor | managed process identity と terminal size を検証し、screen snapshot と live delta を要求する |
| `input` | Client → Supervisor | current attach owner の raw input だけを PTY へ書く |
| `resize` | Client → Supervisor | current attach owner の rows / columns を PTY へ適用する |
| `detach` | Client → Supervisor | subscription を解除し、PTY を維持したまま acknowledgment を返す |
| `close` | Client → Supervisor | impact snapshot token を再検証し、managed process の終了を要求する |
| `screenSnapshot` | Supervisor → Client | attach 時点の virtual terminal state と sequence number を返す |
| `terminalDelta` | Supervisor → Client | snapshot より後の順序付き更新を返す |
| `runtimeChanged` | Supervisor → Client | process、attach owner、thread binding、writer lock set の変化を通知する |
| `processExited` | Supervisor → Client | exit status と未解放 lock を通知する |

`screenSnapshot` の作成中も output drain を止めず、snapshot sequence より新しい delta を後続送信する。client は sequence gap を検出した場合に再 snapshot を要求する。`detach` acknowledgment は input ownership と output subscription の解除後にだけ返し、client は acknowledgment を受けてから terminal mode を復元する。

request / response control frame は request ID、message type、managed process identity を持つ。terminal output frame は managed process identity と単調増加 sequence number を持ち、client が別 session の bytes を誤って描画しないようにする。不正な length、未知の mandatory message、identity mismatch は connection-level error とし、PTY process 自体は維持する。

`startAndAttach` は thread ID 単位の start reservation を atomic に確保し、並行する client や refresh からの重複起動を防ぐ。process 起動後、writer lock が観測されるまで row へ一時的な `Starting` badge を表示し、`Enter` と close を無効化する。timeout または child exit では reservation を解放し、起動 error を一覧へ返す。

#### Managed Process Lifecycle

```mermaid
stateDiagram-v2
    [*] --> Starting: Enter
    Starting --> Attached: PTY and writer bound
    Starting --> Exited: start failure
    Attached --> Detached: Ctrl+]
    Detached --> Attached: Enter
    Attached --> Stopping: close
    Detached --> Stopping: close
    Attached --> Exited: child exit
    Detached --> Exited: child exit
    Stopping --> Exited: child exit
    Exited --> [*]
```

`Attached` と `Detached` は client 接続の状態であり、agent の `Working` / `Idle` とは独立する。`/exit` は child 自身が終了を開始するため、UI 上は `Stopping` を経由せず `Exited` event が先に届く場合を許容する。

#### App-Server Integration

supervisor 起動時は、installed `codex` binary の app-server control socket が ready なら `codex app-server proxy` 経由で接続し、利用できなければ `codex app-server --stdio` を isolated process として起動する。`initialize` response から `codexHome` と platform を取得し、互換性判定に使う version は同じ binary の `codex --version` から取得する。TUI client は app-server へ直接接続せず、supervisor が catalog snapshot と notification を配信する。

v1 は stable API だけを必須とし、`experimentalApi` を有効化しない。control socket への接続と isolated app-server は同じ `AppServerClient` contract を使うが、`ThreadStatus` は接続先 process の loaded state であることを evidence metadata に保持する。別 process が所有する thread の status を authoritative state へ昇格しない。

利用する stable capability は次のとおりとする。

| Capability | Requirement | Use |
| --- | --- | --- |
| `initialize` | Required | `codexHome` と runtime context を取得する |
| `thread/list` | Required | `cwd`、name、preview、updated time、status を列挙する |
| `thread/read` | Fallback required | selected thread の metadata と保存済み状態を再取得する |
| `thread/turns/list` | Preferred | latest persisted turn を pagination で取得する |
| `thread/name/set` | Required | 保存済みまたは loaded thread を rename する |

`thread/turns/list` を提供しない最古対象 version では、`thread/read` の persisted turn summary を compatibility adapter で利用する。どちらからも latest turn を取得できない場合は Agent state を `Unknown` とし、一覧、rename、writer state は維持する。`initialize`、`thread/list`、`thread/name/set` がない場合は内部 database 走査へ fallback せず、利用できない機能と Codex update の必要性を表示して終了する。

current-folder mode では `thread/list.cwd` に process の current working directory を渡し、server-side filter を利用する。all-folders mode では cursor がなくなるまで取得する。取得途中に app-server が overloaded response を返した場合は、jitter 付き exponential backoff で最大 3 回再試行する。schema mismatch、method not found、認識できない enum は compatibility error とし、未知の状態を安全側へ map する。

#### Session Inventory

`SessionCatalog` の domain model は Codex protocol type をそのまま公開せず、UI に必要な contract へ変換する。

| Field | Source | Guarantee |
| --- | --- | --- |
| `ThreadID` | `thread.id` | session 操作の identity とする |
| `Name` | `thread.name` | optional。重複を許可する |
| `Preview` | `thread.preview` | optional display fallback とする |
| `CWD` | `thread.cwd` | session を開く directory と group key に使う |
| `UpdatedAt` | `thread.updatedAt` または `recencyAt` | sort と相対時刻に使う |
| `ProtocolStatus` | `thread.status` | status reducer の一入力とする |
| `Source` | `thread.source` | process classification の補助に使う |
| `Path` | `thread.path` | runtime adapter が対応する場合だけ照合に使う |

catalog refresh は前回 snapshot と thread ID で突き合わせ、`ManagedProcessRegistry` の thread binding と join する。1 process が `/fork` 前後の複数 thread を保持する場合は全 row に同じ managed process identity を関連付け、primary row だけを attach 後の focus target とする。rename や status update で row の identity と keyboard focus が失われないようにし、削除された thread を focus していた場合だけ近接 row へ移動する。

#### Runtime Observation

managed writer は `ManagedProcessRegistry` の process identity と、その PID が保持する writer lock set の一致を根拠に判定する。registry entry だけ、または lock だけでは `Managed` と表示しない。

external writer について、`RuntimeProbe` は `codexHome` 配下の version-specific writer lock adapter を通じて active writer を調べる。現行 adapter は `thread-writer-locks/<thread-id>.lock` を対象とし、file の存在ではなく non-blocking lock の結果で保持中かを判定する。

- lock を取得できる場合は active writer なしと判定し、直ちに unlock する。
- `WouldBlock` の場合は active writer ありと判定し、OS provider で owner を探索する。
- file が存在しない場合は active writer なしと判定する。
- IO error、permission error、未知の配置は `Unknown` とし、close を無効化する。

OS provider は active lock と process の関係を次の evidence で構成する。

| Platform | Owner discovery | Identity validation |
| --- | --- | --- |
| Linux | `/proc/locks`、lock inode、`/proc/<pid>/fd` | process start time、`exe`、`cmdline`、UID |
| macOS | lock path に対する `lsof` の machine-readable output | process start time、executable path、command、UID |

process が lock file を open している事実だけで owner と断定しない。lock が現時点で競合していること、process が同一 inode を参照していること、process identity が inspection snapshot と一致することを組み合わせる。tool 自身を除いて複数の owner candidate が残る場合は `Unknown` とし、close を無効化する。

#### Process Classification

`ProcessController` は owner を次の category へ分類する。

| Category | Conditions | Close policy |
| --- | --- | --- |
| Managed CLI | supervisor registry、process identity、PTY、writer lock set が一致する | attach を許可し、confirmation 後の close は supervisor 経由で行う |
| External Direct CLI | writer lock を所有し、supported Codex CLI invocation と確認でき、shared app-server ではない | attach は拒否し、confirmation 後の close を許可する |
| Shared app-server | command が `app-server` mode、または integration host として識別される | v1 では拒否する |
| Unknown owner | executable、command、UID、lock 対応のいずれかを検証できない | 拒否する |

1 process が複数 writer lock を保持することは分類失敗としない。`/fork` 後の managed CLI または直接起動 CLI でも複数 lock を保持し得るため、全 lock を impact set として user へ示す。impact set に Working session が含まれる場合も close 自体は可能だが、通常より強い warning を表示する。

#### Safe Termination Protocol

Process termination は次の state transition で実行する。

1. managed process では `ManagedProcessRegistry`、external process では `RuntimeProbe` が owner PID、start time、command、UID、所有 lock の snapshot を返す。
2. TUI が impact set と Agent state を表示する。
3. user が close を再確認する。
4. `ProcessController` が同じ項目を再取得し、snapshot と完全一致することを確認する。
5. process が current user 所有の Managed CLI または External Direct CLI であることを再確認する。
6. managed process は supervisor の lifecycle command で、external process は OS adapter で `SIGTERM` を送る。
7. process の消滅と、impact set に含まれる全 lock が取得可能になることを確認する。
8. timeout 時は failure として止まり、明示された場合だけ同じ再検証後に `SIGKILL` を送る。

managed process の PTY と registry entry は child exit を確認してから解放する。process 終了後も lock が競合する場合、別 owner への ownership transition とみなし、成功と報告しない。lock file の削除は stale lock cleanup を含めて Codex 側の責務とし、tool は行わない。

#### Agent State Reduction

`SessionStateReducer` は evidence の優先順位を固定し、状態を都合よく補間しない。

| Priority | Evidence | Result |
| --- | --- | --- |
| 1 | owner app-server の `active` + `waitingOnApproval` または `waitingOnUserInput` | `Needs input / Authoritative` |
| 2 | owner app-server の `active` | `Working / Authoritative` |
| 3 | owner app-server の `idle` | `Idle / Authoritative` |
| 4 | owner app-server の `systemError` | `Error / Authoritative` |
| 5 | active writer + 最新の保存済み turn が in progress | `Working / Derived` |
| 6 | active writer + 最新の保存済み turn が completed または failed | `Idle` または `Error / Derived` |
| 7 | active writer のみ | `Unknown` |
| 8 | writer なし + 最新 turn が completed または failed | `Idle` または `Error / Derived` |
| 9 | その他 | `Unknown` |

保存済み turn の timestamp が catalog refresh より後に進んでいない場合は、in-progress record が crash 後に残った可能性がある。owner process と active lock の両方を確認できない限り `Working` へ昇格しない。

#### Compatibility Boundary

公開 app-server protocol と writer lock runtime adapter は変更安定性が異なるため、別 package として管理する。

- app-server adapter は installed Codex が返す unknown field を無視し、unknown enum を `Unknown` へ変換する。
- writer lock adapter は認識した layout version だけを扱う。
- 未対応 layout では一覧、rename、既存 managed session への attach を維持する。writer が `None` と確認できないため新規 resume と external close は無効化し、Writer state を `Unknown` とする。
- Codex version 文字列だけで内部 layout を断定せず、expected directory と lock semantics の probe が成功した場合だけ adapter を有効化する。
- CI は最古対象 Codex と最新 stable Codex の generated stable schema および black-box fixture を検証する。release 前に最新 stable を更新し、互換性がない場合は release を止める。

#### Security and Data Integrity

- `codex` 起動引数は shell string ではなく argument array として渡す。
- supervisor socket と runtime state file は current user だけが読み書きできる permission にする。
- supervisor は local peer credential を検証し、別 UID の client を拒否する。
- IPC frame length を decode 前に検証し、上限を超える payload で memory を確保しない。
- `thread-id` は UUID として検証し、lock path の path traversal を許可しない。
- lock path は canonical `codexHome` 配下に収まることを確認する。
- process signal は current user が所有する検証済み PID だけに送る。
- PID だけを identity とせず、process start time を必ず組み合わせる。
- session prompt、response、approval 内容を application log へ記録しない。
- PTY output は application log と runtime state file へ記録せず、virtual terminal state と bounded scrollback だけを memory 上に保持する。
- rename 以外の local state mutation を app-server へ要求しない。
- close の成否は signal の送信ではなく、process と lock の再観測で判断する。

#### Test Strategy

`SessionCatalog` は app-server fixture を使った contract test で pagination、重複 name、欠損 preview、異なる `cwd`、unknown field を検証する。supported Codex version ごとの generated schema fixture を保持し、protocol change を CI で検出する。

`SessionStateReducer` は status と evidence の組み合わせを table-driven test で網羅する。特に `Idle / CLI`、`notLoaded / CLI`、stale in-progress turn、unknown owner が期待どおり別状態になることを保証する。

`RuntimeProbe` は test helper process に temporary `codexHome` の lock を保持させ、owner discovery と unlock detection を macOS、Linux で integration test する。実際の Codex process は test で終了しない。

`SupervisorDaemon` は socket permission、peer UID、auto-start、client disconnect、idle shutdown、active managed process がある場合の存続を integration test する。daemon failure の child cleanup は専用 helper process だけを対象とし、実際の Codex process は終了しない。

`PTYBroker` は fake interactive process を使い、screen snapshot、live delta、alternate screen、bounded scrollback、resize、継続 drain、detach 後の実行継続、reattach、二重 attach の拒否、PTY EOF を検証する。大量 output 中に client を切断しても child が backpressure で停止しないことを invariant とする。

PTY feasibility test は fake TUI に加えて installed Codex CLI の smoke session を使用し、attach、detach、resize、reattach、`/exit` の画面遷移を人間が比較できる capture と自動 assertion の両方で確認する。alternate screen または input forwarding を再現できない場合は後続実装を開始しない。

`ProcessController` は専用 helper process だけを対象に、managed / external の signal 経路、PID start time mismatch、owner change、複数 lock、Working impact、`SIGTERM` timeout、force confirmation を検証する。snapshot が変化した場合に signal が送られないことを invariant とする。

`TUIClient` は pure update test で focus の維持、current/all folders 切り替え、rename rollback、close の二段階確認、`Ctrl+]` の非転送、detach 後の focus 復元、`processExited` 後の一覧復帰を検証する。

end-to-end test は temporary `CODEX_HOME` と fake app-server / fake `codex resume` process を使い、一覧、rename、open、detach、一覧終了後の process 生存、reattach、`/exit` 相当の終了、close confirmation を実 filesystem 上で確認する。`/fork` 相当で 1 PID の writer lock set が変化する fixture を含め、一覧の binding と impact set が追従することを確認する。

platform integration test は macOS と Linux の native runner で実行し、writer owner discovery、PID start time、UID、複数 lock、`SIGTERM` 後の unlock を同じ contract suite から検証する。platform ごとの evidence が欠けた build は v1 release artifact に含めない。

## Alternatives Considered

### Codex の SQLite と JSONL を直接読む・更新する

session discovery は実現できるが、schema と migration へ強く依存し、Codex と同時に更新した場合の整合性を保証できない。rename を含む write は corruption risk があるため採用しない。

### Writer lock file を削除して resume 可能にする

file を削除しても既存 process の writer は生存し、single-writer invariant を破壊する。別 process が新しい lock file を作成すると同じ thread に複数 writer が生じ得るため採用しない。

### `ps` や `lsof` で見つけた Codex process をそのまま終了する

PID reuse、wrapper process、shared app-server、複数 thread への影響を区別できない。lock ownership と process identity の再検証を伴わない終了は採用しない。

### `codex resume` を foreground child として起動する

実装は単純だが、一覧へ戻るには child process を終了する必要がある。agent を動かしたまま detach し、同じ interactive session へ再接続する要件を満たさないため採用しない。

### `tmux` または `screen` を session host にする

成熟した detach / attach を利用できるが、外部依存、session naming、process ownership、cross-platform packaging が `codex-agents` の contract 外へ分散する。writer impact と一覧 metadata を同じ identity で扱いにくいため、v1 は専用 supervisor と PTY broker を採用する。

### Detached 期間の raw PTY bytes だけを ring buffer に保持する

容量は制限できるが、alternate screen や cursor movement を途中から replay すると表示を正しく復元できない。virtual terminal state の current screen と bounded scrollback を保持する方式を採用する。

### Codex CLI を fork して session manager を組み込む

内部 API を直接利用できる一方、upstream 追従と配布の負担が大きい。installed Codex と協調する standalone tool の方が導入しやすいため採用しない。

### app-server の `ThreadStatus` だけを表示する

別 process の writer ownership を表さず、`notLoaded` と停止中を同一視する危険がある。agent と writer の二軸 model を満たさないため採用しない。

## Open Questions

| Question | Decision Point |
| --- | --- |
| Codex TUI の alternate screen、OSC sequence、resize を十分に再現できる virtual terminal implementation はどれか | Plan milestone M1 の PTY feasibility gate |
| macOS の standalone binary、npm wrapper、Desktop integration を十分な精度で分類できるか | Plan milestone M7 の process classification gate |
| 保存済み turn status が対象 Codex version 間で安定しない場合、Derived `Working` を維持できるか | Plan milestone M7 の compatibility fixture review |
| Codex が writer owner、ownership transfer、thread unload を公開 API として提供した場合、どの version から private runtime adapter を廃止できるか | Codex stable API に ownership contract が追加された release |
| active writer へ attach する公開 contract が追加された場合、managed PTY attach と external close / resume のどこまでを置き換えるか | ownership API 採用時の DesignDoc review |
| 複数 client の read-only observation で入力 owner の移譲をどう扱うか | Lower-Priority Goal の着手前 |
