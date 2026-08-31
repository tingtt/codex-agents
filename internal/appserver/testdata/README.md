# app-server contract fixture

このディレクトリは、Codex app-server の stable API に対する互換性テスト用 fixture を保持する。

- `0.147.0`: 最古の対応対象。`thread/turns/list` がないため、`thread/read` の persisted turns を使う。
- `0.151.0`: 2026-08-31 時点の latest stable。`thread/turns/list` を優先する。

`schema-contract.json` は各 release の `codex app-server generate-json-schema` から、実装が依存する method と field だけを抽出したもの。response fixture は pagination、同名 thread、preview 欠損、unknown field と unknown enum を検証する。fixture に prompt、response、approval の本文は保存しない。

参照元:

- [OpenAI Codex `rust-v0.147.0`](https://github.com/openai/codex/releases/tag/rust-v0.147.0)
- [OpenAI Codex `rust-v0.151.0`](https://github.com/openai/codex/releases/tag/rust-v0.151.0)
