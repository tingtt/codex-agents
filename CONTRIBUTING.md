# Contributing

## Releasing

release は `v*` tag の push を契機に実行します。CI は Linux と macOS 向けの実行ファイルを cross-build し、GitHub Release へ公開します。

### Versioning

[Semantic Versioning](https://semver.org/) に従います。

| 変更 | 例 |
| --- | --- |
| 後方互換性のない変更 | `v2.0.0` |
| 後方互換性のある機能追加 | `v1.1.0` |
| bug fix | `v1.0.1` |

### Tag commit の形式

GitHub Release の本文は tag commit のメッセージから生成されます。1 行目を release title、3 行目以降を release notes として扱います。

```text
release: v1.2.0

\## NEW FEATURE

- abc1234 Add support for multiple input files

\## BUG FIX

- def5678 Fix crash when metadata key is missing
```

2 行目は空行にします。見出しは Git が comment として除去しないように `\##` と書きます。release workflow が GitHub Release の作成時に `##` へ戻します。

### Release の作成

release commit と tag は分けて push します。先に commit の CI 成功を確認し、その後に同じ commit へ tag を作成します。

```sh
# 1. release notes を含む commit を作成する。
git commit -m 'release: v1.2.0

\## NEW FEATURE

- abc1234 Add support for multiple input files'

# 2. commit を push し、CI の成功を確認する。
git push origin main

# 3. 同じ commit に tag を作成し、tag だけを push する。
git tag v1.2.0
git push origin v1.2.0
```

tag が push されると、次の 4 つの実行ファイルが公開されます。

- `codex-agents-linux-amd64`
- `codex-agents-linux-arm64`
- `codex-agents-darwin-amd64`
- `codex-agents-darwin-arm64`
