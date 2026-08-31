# Compatibility policy

`codex-agents` v1 supports macOS and Linux with Codex CLI versions from the
minimum supported release through the stable release recorded below.

| Track | Codex CLI version | Purpose |
| --- | --- | --- |
| Minimum | `0.147.0` | Prevent accidental use of newer stable API fields |
| Latest stable | `0.151.0` | Detect current stable protocol or runtime drift |

Before a release:

1. Confirm the latest stable version from the official Codex release source.
2. Update the latest-stable version in this document and CI fixtures together.
3. Regenerate stable app-server schemas without enabling experimental APIs.
4. Run `task verify` on native macOS and Linux runners for both version tracks.
5. Stop the release if stable schema or writer-lock behavior is incompatible.

The scheduled compatibility workflow installs both tracks from the official
`@openai/codex` package and runs the isolated app-server handshake on native
macOS and Linux. The version pins are updated only together with the matching
schema fixtures under `internal/appserver/testdata`.

Version strings alone must not enable a writer-lock adapter. The expected lock
layout and lock semantics must also pass a read-only probe. Unsupported layouts
remain observable as `Unknown`; they must not enable resume or close actions.
