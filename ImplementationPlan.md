# Implementation Plan: codex-agents v1

**Status:** In progress
**Execution Authorization:** Approved by Issue #1 implementation request on 2026-08-29
**Target:** macOS and Linux

## Outcome

フォルダごとの Codex session を一覧し、rename、managed CLI の open / attach / detach / reattach、agent と writer の状態表示、安全な active writer close を行える `codex-agents` v1 を実装する。

最初の end-to-end slice で `resume → detach → overview → reattach → exit` を成立させる。external writer の観測と close は、その lifecycle 基盤を壊さずに追加する。

### Related Documents

- [DesignDoc: codex-agents](https://github.com/tingtt/codex-agents/blob/main/DesignDoc.md)
- [openai/codex Issue #38144](https://github.com/openai/codex/issues/38144)
- [Codex app-server README](https://github.com/openai/codex/blob/main/codex-rs/app-server/README.md)
- [Codex thread writer lock](https://github.com/openai/codex/blob/main/codex-rs/thread-store/src/local/writer_lock.rs)
- [creack/pty](https://github.com/creack/pty)
- [rcarmo/go-te](https://github.com/rcarmo/go-te)

## Approved Constraints

- v1 は macOS と Linux を同時に release 対象とする。
- detach は後付け機能ではなく、最初の managed-session vertical slice に含める。
- Codex の SQLite、JSONL、writer lock file を直接更新または削除しない。
- external process の終了は owner と impact set を再検証した場合だけ許可する。
- shared app-server、Codex Desktop、VS Code、unknown owner は v1 の close 対象にしない。
- supervisor restart 後の PTY 復元、Windows、複数 read/write client は v1 に含めない。
- 実装はこの Plan の承認後に開始する。

## Definition of Done

| Requirement | Observable Evidence |
| --- | --- |
| Current-folder list | current working directory と完全一致する session だけが表示される contract test と TUI test |
| All-folders list | `cwd` group、status priority、updated time の順序を検証する TUI test |
| Open / resume | 選択した thread ID と `cwd` で `codex resume` が 1 process だけ起動する end-to-end test |
| Detach | `Ctrl+]` 後も child PID と writer lock が生存し、overview が同じ row を focus する end-to-end test |
| Reattach | detach 中に進んだ terminal state を復元し、input と resize が同じ PTY に届く end-to-end test |
| Rename | `thread/name/set` 成功後だけ label が変わり、失敗時に rollback する contract test と TUI test |
| Agent state | evidence level を含む reducer table test。確証がない状態を `Working` にしない |
| Writer state | `None`、`Managed`、`CLI`、`Shared`、`Unknown` を macOS / Linux の共通 suite で検証する |
| Safe close | confirmation 後も process identity と impact set が一致する場合だけ helper process に signal が届く integration test |
| Issue #38144 recovery | 1 PID が複数 writer lock を保持する fixture で全 impact を表示し、close 後に対象 session を resume できる end-to-end test |
| Data integrity | test 前後の rollout と metadata の checksum が rename 以外で変化しない assertion |
| Cross-platform release | macOS と Linux の native CI で `task verify` が成功し、platform-specific test が skip されていない |

## Architecture Baseline

### Package Boundaries

| Package | Responsibility | Must Not |
| --- | --- | --- |
| `cmd/codex-agents` | client 起動、daemon auto-start、CLI flags | session state を直接読む |
| `internal/tui` | overview、rename、confirmation、attached terminal の state transition | OS process を操作する |
| `internal/protocol` | framed IPC、handshake、request / event type、sequence validation | domain judgment を持つ |
| `internal/supervisor` | connection、start reservation、managed lifecycle、event fan-out | terminal output を永続化する |
| `internal/pty` | PTY、virtual terminal、snapshot、delta、resize、detach | Codex metadata を推測する |
| `internal/appserver` | stable JSON-RPC、pagination、capability fallback | SQLite や rollout を直接更新する |
| `internal/session` | catalog join、sorting、Agent / Writer reducer | signal を送る |
| `internal/runtime` | writer lock と process evidence の共通 contract | unknown owner を closeable にする |
| `internal/runtime/darwin` | `lsof` と Darwin process identity | Linux の `/proc` を仮定する |
| `internal/runtime/linux` | `/proc/locks`、fd、start time、UID | command name だけで owner を確定する |
| `internal/process` | impact snapshot、再検証、signal、unlock confirmation | PID だけを identity にする |
| `internal/testkit` | fake app-server、fake TUI、lock holder、process helper | production package から import される |

### Repository Interface

初期実装では次の job-runner interface を提供する。

| Command | Contract |
| --- | --- |
| `task fmt` | Go と Markdown の format を適用する |
| `task lint` | `go vet`、static analysis、Markdown check を実行する |
| `task test` | platform-independent unit / contract test を実行する |
| `task test:race` | supervisor、registry、protocol、PTY の race test を実行する |
| `task test:integration` | current platform の socket、PTY、lock、process test を実行する |
| `task test:e2e` | fake app-server と fake Codex process の user journey を実行する |
| `task verify` | format check、lint、test、race、integration、e2e を release 条件で実行する |

## Work Loops

### Execution Loop

各 work item は次の順序で進める。

1. `AGENTS.md`、DesignDoc、Plan、working tree、対象 Codex version を観測する。
2. milestone の acceptance criteria から、独立して検証できる最小変更を 1 つ選ぶ。
3. production code と、その contract を観測する test を同じ変更で追加する。
4. scoped test を実行し、失敗時は同じ work item 内で原因を修正する。
5. package boundary と invariant に対する review を行う。
6. `task verify` または milestone 指定の gate command を実行する。
7. Plan の milestone status と evidence を更新し、次の item へ進むか gate で停止する。

1 回の loop で複数 milestone を跨がない。失敗した check を skip、弱い assertion、platform 除外で通過させない。

### Control Loop

| Invariant | Check | Failure Action |
| --- | --- | --- |
| 1 thread に managed start は同時に 1 件だけ | concurrent `startAndAttach` integration test | reservation boundary へ戻る |
| detach は process を終了しない | child PID、start time、writer lock の before / after assertion | PTY / supervisor lifecycle へ戻る |
| client disconnect は output drain を止めない | detached burst-output test | PTY read loop と backpressure 処理へ戻る |
| attach owner 以外の input は届かない | second-client protocol test | protocol authorization へ戻る |
| unknown external owner は終了できない | classification table test | runtime evidence reducer へ戻る |
| confirmation 後に対象が変化したら signal を送らない | snapshot-token mismatch test | process revalidation へ戻る |
| daemon crash 後に unattachable writer を孤立させない | watchdog integration test | platform lifecycle adapter へ戻る |
| Codex local state を直接変更しない | package dependency review と filesystem mutation test | app-server boundary へ戻る |
| unsupported schema / lock layout は安全側へ倒す | compatibility fixture | compatibility adapter へ戻る |

### Learning Loop

human review、failed check、upstream Codex change が発生した場合は、修正前に次へ分類する。

| Intervention | Return Point | Reusable Update |
| --- | --- | --- |
| 要求の解釈が違う | DesignDoc の UX / Goal | acceptance criteria を更新する |
| Codex contract を見落とした | app-server / runtime observation | fixture と source link を追加する |
| terminal sequence を再現できない | PTY feasibility | conformance fixture を追加し dependency を再評価する |
| OS ごとに owner 判定が異なる | platform adapter | 共通 evidence contract と platform test を更新する |
| destructive action の証拠が不足する | safe termination protocol | close を無効化し、新しい evidence を必須化する |
| race や deadlock が再発する | supervisor / registry invariant | deterministic stress test を追加する |

task-local correction は先に test と current milestone へ反映する。別 OS や別 project に一般化するのは、2 つ目の再現例または共通 contract の根拠が得られた後とする。

### Global Stop Conditions

次の場合は自動で後続 milestone へ進まず、evidence と選択肢を提示して user 判断を待つ。

- 実 Codex TUI の screen を detach / reattach 後に再現できない。
- Codex の stable API だけでは session list または rename を実現できない。
- writer owner と PID identity を current user の process へ一意に対応付けられない。
- macOS または Linux の watchdog が daemon crash 後の orphan を防げない。
- test が実 session、Desktop、VS Code、shared app-server を終了する可能性がある。
- Codex update により writer lock layout または app-server schema が非互換になった。
- DesignDoc の保証を弱めないと milestone を通過できない。

## Milestone Plan

### Dependency Order

| Milestone | Depends On | User Gate |
| --- | --- | --- |
| M0. Bootstrap and contracts | None | No |
| M1. PTY feasibility | M0 | Yes |
| M2. Supervisor protocol | M0 | No |
| M3. Managed process runtime | M1, M2 | No |
| M4. App-server catalog | M0 | No |
| M5. Overview TUI | M2, M4 | No |
| M6. Managed vertical slice | M3, M5 | Yes |
| M7. Runtime observation and status | M4, M6 | No |
| M8. Safe writer close | M7 | Yes |
| M9. Hardening and release | M6, M7, M8 | Yes |

M1、M2、M4 は M0 後に独立して進められる。M6 より前に feature scope を広げず、detach / reattach の vertical slice を最優先で閉じる。

### M0. Bootstrap and Contracts

#### Changes

- Go 1.25 module、`cmd/` と `internal/` の package skeleton、Taskfile を作成する。
- CI を macOS / Linux の native matrix で作成する。
- `internal/testkit` に fake app-server、interactive fake TUI、lock holder、signal helper の入口を作る。
- supported Codex version policy を `0.147.0` と release 時点の最新 stable に固定し、stable schema fixture の更新手順を作る。
- DesignDoc と Plan を repository 内の実装に隣接する位置へ配置する。

#### Verification

- `task verify` が空の skeleton でも両 OS で実行できる。
- platform test が「対象 OS では実行」「非対象 OS では build 対象外」になり、silent skip しない。
- package dependency test が `tui → supervisor protocol`、`supervisor → domain adapters` の方向を維持する。

#### Exit Gate

job-runner interface と CI matrix が安定し、後続 milestone が同じ verification command を再利用できること。

### M1. PTY Feasibility

#### Changes

- `creack/pty` で fake full-screen TUI を PTY 内に起動する spike を作る。
- `go-te` を第一候補として、alternate screen、UTF-8 wide character、true color、cursor、erase、OSC title、scrollback を解析する。
- virtual screen を ANSI snapshot と ordered delta に変換し、別 terminal へ復元する最小 path を作る。
- resize、detach、detached output drain、reattach を fake TUI と実 Codex CLI smoke session で確認する。

#### Verification

- detached 中に fake TUI の counter が進み続ける。
- detached client がない状態で 32 MiB を出力しても child が sentinel を完了する。
- 80×24 から 120×40 へ resize した後の snapshot が golden screen と一致する。
- alternate screen と primary screen の切り替え後も cursor と cell attributes が一致する。
- `Ctrl+]` は child へ届かず、250 ms 内の二連打だけ literal byte を 1 回送る。
- 実 Codex CLI の attach、detach、reattach、`/exit` を screen capture と process observation で確認する。prompt や response 本文は evidence に保存しない。

#### Exit Gate

user が screen fidelity と key feel を確認し、virtual terminal implementation を承認する。いずれかの必須 sequence を再現できない場合は実装を止め、DesignDoc の PTY design と `tmux` alternative を再評価する。

### M2. Supervisor Protocol

#### Changes

- length-prefixed frame codec、control JSON、raw input / output frame を実装する。
- protocol major version、request ID、process identity、sequence number を検証する。
- Unix socket の secure runtime directory、`0600` socket、Linux `SO_PEERCRED`、Darwin peer credential を実装する。
- daemon auto-start、ready handshake、duplicate daemon prevention、idle shutdown を実装する。

#### Verification

- fragmented read / write、multiple frames、oversized frame、unknown mandatory message を codec test と fuzz test で検証する。
- 別 UID 相当の connection helper を拒否し、same UID client だけを受理する。
- 20 client の同時 auto-start で daemon と socket が 1 件だけ生成される。
- client が sequence gap を検出し、再 snapshot を要求できる。

#### Exit Gate

process をまだ起動しない protocol fixture で、client reconnect と daemon lifecycle が race detector を通過すること。

### M3. Managed Process Runtime

#### Changes

- start reservation、managed process registry、PTY broker、bounded terminal state を実装する。
- atomic runtime state file と stale-entry validation を実装する。
- Linux parent-death signal と macOS watchdog helper を実装する。
- child exit、PTY EOF、graceful close、daemon crash の event を supervisor protocol へ接続する。

#### Verification

- concurrent start request から child が 1 process だけ生成される。
- last client disconnect 後も child と PTY drain が継続する。
- daemon graceful shutdown は active managed process がある場合に拒否される。
- daemon を強制終了した場合、watchdog が helper child を終了し writer lock を解放する。
- stale registry の PID reuse、start time mismatch、missing PTY を `Managed` として復元しない。

#### Exit Gate

fake child の lifecycle が macOS / Linux で同じ contract suite を通過し、orphan writer を残さないこと。

### M4. App-Server Catalog

#### Changes

- control socket proxy と isolated stdio を同じ `AppServerClient` interface で実装する。
- `initialize` / `initialized`、request correlation、notification、overload retry を実装する。
- `thread/list` の current-folder filter と all-folders pagination を実装する。
- `thread/read`、`thread/turns/list` fallback、`thread/name/set` を実装する。
- protocol type を domain `Session` へ変換し、unknown field / enum を安全側へ変換する。

#### Verification

- `0.147.0` と最新 stable の fixture で list、pagination、`cwd`、duplicate name、missing preview、rename を検証する。
- `-32001` overload は jitter 付きで最大 3 回だけ retry する。
- connection 切断後に reconnect し、authoritative catalog snapshot を取り直す。
- isolated app-server の `notLoaded` を external / managed CLI の `Idle` と誤判定しない。

#### Exit Gate

Codex local database を直接読まず、stable API だけで catalog と rename が成立すること。

### M5. Overview TUI

#### Changes

- current / all folders、group、sort、focus、filter、refresh の pure model を実装する。
- Agent state、Writer state、evidence level、relative updated time、short thread ID を描画する。
- inline rename と rollback、disabled action の理由、error feedback を実装する。
- supervisor snapshot / event を Bubble Tea message へ変換する。

#### Verification

- row update、rename、refresh 後も thread ID によって focus が維持される。
- empty name / preview、duplicate name、deleted focused row、narrow terminal を golden test で確認する。
- `Ctrl+A`、`Ctrl+R`、`/`、`R`、`Esc` の state transition を pure update test で確認する。
- app-server error と unsupported capability が destructive action を有効化しない。

#### Exit Gate

fake catalog だけで一覧、検索、rename、current / all folders の user journey が完結すること。

### M6. Managed Vertical Slice

#### Changes

- overview の `Enter` を `startAndAttach` / `attach` へ接続する。
- attached terminal の raw input、screen snapshot、delta、resize を実装する。
- `Ctrl+]` detach、二連打 literal、detach acknowledgment 後の terminal restore を実装する。
- reattach、second-client rejection、`processExited`、`/exit` 後の overview return を実装する。
- `/fork` 後の writer lock set と primary row の更新 path を接続する。

#### Verification

- fake app-server / fake Codex で `list → open → detach → list → reattach → exit` を 30 回反復する。
- TUI client 自体を終了して再起動しても detached child へ reattach できる。
- attach 中に client を kill しても child が生存し、次 client が attach できる。
- detached session の output burst と resize 後も sequence gap または screen corruption がない。
- 1 PID が parent / fork child の複数 lock を持つ場合、関連 row が同じ managed identity を示す。

#### Exit Gate

user が実 Codex CLI で一覧へ戻る導線、detach key、reattach screen、`/exit` 後の復帰を確認する。ここを通過するまで external close を UI へ公開しない。

### M7. Runtime Observation and Status

#### Changes

- writer lock layout probe と non-blocking lock observation を実装する。
- Linux の `/proc/locks`、fd inode、process start time、executable、cmdline、UID adapter を実装する。
- macOS の machine-readable `lsof`、process start time、executable、command、UID adapter を実装する。
- Managed CLI、External Direct CLI、Shared app-server、Unknown owner の classifier を実装する。
- app-server status、persisted turn、writer evidence を Agent / Writer state reducer へ統合する。

#### Verification

- 同じ platform-neutral fixture を macOS / Linux adapter contract test から実行する。
- lock file が存在するだけ、open しているだけ、PID が一致するだけでは owner と判定しない。
- PID reuse、wrapper process、複数 candidate、permission error を `Unknown` にする。
- active writer と latest persisted in-progress turn の両方がない限り Derived `Working` にしない。
- `activeFlags` の waiting state は接続先 app-server 自身が owner の場合だけ Authoritative `Needs input` にする。

#### Exit Gate

macOS と Linux の両方で Direct CLI を一意に分類でき、判断不能な fixture がすべて close-disabled になること。

### M8. Safe Writer Close

#### Changes

- owner identity、start time、command、UID、全 writer lock を含む impact snapshot token を実装する。
- close confirmation、Working warning、disabled reason、timeout feedback を実装する。
- confirmation 後の完全再検証、`SIGTERM`、5 秒 unlock observation を実装する。
- force close は独立した再確認と再検証を要求し、自動 `SIGKILL` を禁止する。
- managed process は supervisor、external Direct CLI は OS adapter を通るように分離する。

#### Verification

- signal test の対象を dedicated helper と temporary `CODEX_HOME` の throwaway Codex session に限定する。
- snapshot の PID、start time、command、UID、impact set のどれかを変えると signal が 0 件になる。
- 1 PID が複数 lock を持つ場合、全 session を confirmation に表示する。
- `SIGTERM` timeout 後に自動 `SIGKILL` が送られない。
- close 後も別 owner が lock を保持した場合は成功と報告しない。
- Issue #38144 が upstream で再現する場合は parent / fork session を throwaway data で確認する。修正済みの場合も multi-lock helper fixture の recovery contract を維持する。

#### Exit Gate

user が confirmation 内容と destructive action の境界を review し、`Ctrl+X` の有効化を承認する。承認前は build-time flag ではなく runtime capability として close を disabled に保つ。

### M9. Hardening and Release

#### Changes

- daemon restart、client crash、terminal close、Codex crash、app-server reconnect の stress test を追加する。
- protocol parser、catalog decoder、status reducer を fuzz test 対象にする。
- minimum / latest Codex compatibility workflow と release checklist を作る。
- README に installation、key map、status legend、recovery、security boundary を記載する。
- macOS arm64 / amd64、Linux arm64 / amd64 の versioned artifact を作る。

#### Verification

- macOS と Linux の native CI で `task verify` が成功する。
- `go test -race` を supervisor / PTY stress fixture で複数回実行して deadlock と leak がない。
- binary を clean environment に install し、installed Codex を discovery できる。
- unsupported Codex、unknown lock layout、missing `lsof`、missing `/proc` の error message と disabled action を確認する。
- release checklist が Definition of Done の各 requirement を test log または manual evidence へ対応付ける。

#### Exit Gate

user が macOS / Linux の compatibility evidence、known limitations、destructive close の warning を確認し、v1 release を承認する。

## Evidence Record

実装中は milestone 完了時に次の形式でこの section を更新する。claim だけで完了にせず、command、test、manual review のいずれかへ結び付ける。

| Milestone | Status | Commit / PR | Automated Evidence | Manual Evidence | Remaining Risk |
| --- | --- | --- | --- | --- | --- |
| M0 | Complete | working tree | `task verify` (macOS 14 / Go 1.26); native macOS/Linux CI matrix and platform markers | Package boundaries, job-runner commands, compatibility policy, and CI matrix reviewed | First Linux CI execution remains to be observed |
| M1 | Complete | working tree | `task verify`; 32 MiB detached drain; detach/reattach/resize; ANSI snapshot; terminal conformance and detach-key tests | 2026-08-31: user confirmed real Codex detach/reattach and verified `/exit` leaves no active writer | Enhanced keyboard protocol remains outside this spike; managed launch policy must preserve the approved legacy detach behavior |
| M2 | Complete | working tree | `task verify`; frame codec fuzz/fragmentation; protocol contract; peer UID/socket permission; 20-client auto-start; reconnect/idle lifecycle under race detector | Process-free supervisor fixture completed ready handshake, reconnect, and idle shutdown | Linux peer-credential path awaits first native Linux CI execution |
| M3 | Complete | working tree | `task verify` on macOS; Go 1.25 Linux container race suite; 20-way child start reservation; atomic state/stale identity tests; PTY Broker lifecycle | fake daemon crash terminated guarded helper and released writer lock on both Darwin watchdog and Linux `Pdeathsig` contract suites | Production Codex child lifecycle remains gated by M6 real-CLI verification |
| M4 | Complete | working tree | `task verify`; macOS/Linux race suites; 0.147.0 and 0.151.0 schema/response fixtures; correlation, overload, reconnect, pagination, rename, fallback, reducer tests | isolated real Codex 0.147.0 and 0.151.0 completed stable `initialize` / `initialized` / `thread/list` smoke with temporary `CODEX_HOME` | Future Codex stable schema drift remains release-gated by fixture refresh |
| M5 | Complete | working tree | `task verify`; macOS/Linux Bubble Tea race tests; focus/filter/rename/safety pure-update tests; wide/narrow golden views | fake catalog journey covers list, current/all folders, search, rename success/rollback, refresh, and quit | Visual styling remains intentionally minimal until M6 real terminal review |
| M6 | Complete | working tree | `task verify` on macOS; Go 1.25 Linux container race suite; 30-cycle fake `list → open → detach → list → reattach → exit`; attached-client disconnect recovery; second-client rejection; multi-lock row binding; direct-TTY detach-key tests | 2026-08-31: user confirmed real Codex list return, same-screen reattach, `/exit` cleanup, and no screen/input/session-selection defects | External writer observation remains scoped to M7 |
| M7 | Complete | working tree | `task verify` on macOS; Go 1.25 Linux container race suite; identical real lock-holder provider contract on both OSes; Direct/Shared/Unknown classifier table; multi-lock impact discovery; registry/runtime identity match; reducer freshness and owner-authority tests | No manual gate required; M6 real Codex flow remained covered by the 30-cycle regression suite | Private writer-lock layout remains release-gated by the supported-version compatibility policy |
| M8 | Complete | working tree | `task verify` on macOS; Go 1.25 Linux container normal/race/integration/e2e suites; complete-token mutation rejects every signal; dedicated helper covers managed/external routing, multi-lock release, timeout without auto-kill, explicit force, and ownership transition | 2026-08-31: user approved the confirmation content and destructive-action boundary; runtime close capability enabled afterward | Private writer-lock evidence remains fail-closed and compatibility-gated |
| M9 | Complete | release preparation | extended `task verify` on native macOS and Linux container; repeated race stress; bounded protocol/catalog/reducer fuzzing; real Codex 0.147.0/0.151.0 isolated handshakes on macOS/Linux; four v0.1.0 target binaries and clean-container version smoke | 2026-08-31: user accepted the M6/M8 behavior and the detach writer-classification fix; v0.1.0 release preparation approved through local commit | First GitHub-hosted workflow execution, final target-device artifact smoke, tag creation, and push remain review-gated |

## Execution Approval

Plan 承認後は M0 から開始し、M1、M6、M8、M9 の user gate で必ず停止する。承認は Plan 全体の実装開始を許可するが、各 gate の未解決リスク受容までは意味しない。
