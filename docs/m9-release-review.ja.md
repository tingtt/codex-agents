# M9 v1 Release Review

M9 の実装と local release verification は完了しています。v0.1.0 の local commit を作成した後、review のため tag 作成と push の前で停止します。

## Release candidate

次の 4 target を version `0.1.0` 付きで cross-build し、実行ファイルを生成しました。

| OS | Architecture | Build evidence |
| --- | --- | --- |
| macOS | amd64 | Mach-O x86_64 |
| macOS | arm64 | Mach-O arm64、`--version` 実行済み |
| Linux | amd64 | static ELF x86-64、clean Linux container で `--version` 実行済み |
| Linux | arm64 | static ELF aarch64 |

release workflow は `tingtt/3mfctl` と同じく `v*` tag を契機に同じ 4 つの実行ファイルを生成します。tag commit の 3 行目以降を release notes として抽出し、GitHub Release を公開します。通常の verification workflow は push と pull request で別途実行されます。

## Compatibility evidence

| Track | Codex CLI | macOS | Linux |
| --- | --- | --- | --- |
| Minimum | `0.147.0` | isolated handshake 成功 | clean container handshake 成功 |
| Latest stable | `0.151.0` | isolated handshake 成功 | clean container handshake 成功 |

latest stable は 2026-08-31 時点の公式 `@openai/codex` package と照合しています。scheduled workflow は両 version を macOS/Linux で毎週再検証します。

macOS と Linux の `task verify` は、fmt、vet、Staticcheck、通常 test、race、integration、e2e、lifecycle stress、bounded fuzz を含めて成功しました。Linux gate で見つかった Linux 専用 error 表記も修正後に全 suite を再実行しています。

## Release 前に受容が必要な制約

- Windows は対象外です。
- 1 managed process へ同時 attach できる read/write client は 1 件です。
- external Direct CLI の PTY へ attach できません。
- daemon restart 後の PTY 復元は保証しません。
- writer 判定は private lock layout の read-only observation に依存し、未知の layout は `Unknown` として操作を無効化します。
- enhanced keyboard protocol を無効化し、承認済みの legacy `Ctrl+]` detach を維持します。
- GitHub Actions workflow の初回実行結果は、変更を push するまで取得できません。local macOS と Linux container では同じ gate が成功しています。

## Destructive close の最終確認

- 最初の `Ctrl+X` は impact confirmation を開くだけで signal を送りません。
- confirmation 中の 2 回目の `Ctrl+X` は、完全再検証に成功した場合だけ `SIGTERM` を送ります。
- 5 秒 timeout 後も自動で `SIGKILL` を送りません。
- 最初の `F` は force confirmation を開くだけです。2 回目の `F` は再度完全検証した場合だけ `SIGKILL` を送ります。
- shared、unknown、foreign owner、変更された impact token は close-disabled です。

## Release gate

[release checklist](release-checklist.ja.md) と上記の known limitations、compatibility evidence、destructive close warning を確認してください。local commit の review 後に main branch を push し、その成功を確認してから `v0.1.0` tag を作成・push します。tag と push は review 承認まで行いません。
