# v1 Release Checklist

この checklist は、v1 release の可否を evidence に基づいて判断するために使います。すべての必須項目が確認できるまで tag を作成しません。

## Automated evidence

- [ ] macOS と Linux の native `task verify` が成功している。
- [x] lifecycle stress test が race detector 下で複数回成功している。
- [x] minimum Codex `0.147.0` と latest stable `0.151.0` の isolated app-server handshake が両 OS で成功している。
- [x] versioned schema fixture と stable method contract が両 version で成功している。
- [x] protocol parser、catalog decoder、status reducer の bounded fuzz が成功している。
- [x] darwin/linux × amd64/arm64 の 4 つの実行ファイルが生成されている。
- [ ] clean temporary directory へ build した `codex-agents --version` が成功し、同じ job で installed Codex を discovery できる。

## Safety evidence

- [x] `Ctrl+]` の detach、同一画面への reattach、`/exit` 後の writer cleanup が実 Codex で確認されている。
- [x] unknown、shared、foreign UID、PID reuse、ambiguous owner が close-disabled になる。
- [x] close confirmation が PID、起動時刻、UID、command、全影響 session、Agent 状態を表示する。
- [x] impact token の 1 項目でも変化すると signal が 0 件になる。
- [x] `SIGTERM` timeout 後に自動 `SIGKILL` が送られない。
- [x] force close は独立した `F` の再確認と完全再検証を要求する。
- [x] process 終了後に別 owner が lock を保持した場合は成功と報告しない。
- [x] signal test は dedicated helper と throwaway data だけを対象にしている。

## Manual release review

- [ ] README の installation、key map、status、recovery、security boundary が artifact の実挙動と一致している。
- [ ] [compatibility policy](compatibility.md) の latest stable version と公式 Codex release が一致している。
- [ ] known limitations と private writer-lock layout への依存を受容する。
- [ ] destructive close warning と force close 境界を受容する。
- [ ] release candidate の実行ファイルが対象 OS で起動できる。
- [ ] `codex-agents --version` が tag version と一致する。

## Definition of Done mapping

| Requirement | 主な evidence |
| --- | --- |
| current/all folder catalog、検索、rename | TUI pure update、app-server contract、supervisor rename test |
| managed start、detach、reattach、exit | 30-cycle vertical slice、PTY stress、M6 manual review |
| Agent/Writer の独立状態 | reducer table/fuzz、runtime owner contract |
| safe writer close | snapshot mutation、timeout、force、ownership transition、M8 review |
| crash/reconnect recovery | daemon restart、client disconnect、Codex helper exit、app-server reconnect stress |
| supported-version compatibility | versioned fixture、scheduled minimum/latest native workflow |
| distributable artifacts | tag 起動の release workflow、4 target の実行ファイル、version smoke |

## Release decision

- [ ] 上記 evidence を確認し、v1 release を承認する。
- [ ] 未完了項目、既知の blocker、承認者、確認日を release notes に記録する。
