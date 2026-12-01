# rawroom (npm launcher)

This package runs [rawroom](https://github.com/lostsh/rawroom), a fast,
offline photo editor for scripts and AI agents (formerly `pixclia`), through `npx`:

```sh
npx -y rawroom edit IMG.CR3 -o out.jpg --resize 2048
npx -y rawroom mcp          # MCP server over stdio
```

MCP client configuration:

```json
{"mcpServers": {"rawroom": {"command": "npx", "args": ["-y", "rawroom", "mcp"]}}}
```

On first use the launcher downloads the rawroom binary of the same version
for your OS and CPU from the GitHub release, checks it against the
release's `checksums.txt`, and caches it (`~/.cache/rawroom`, or
`%LOCALAPPDATA%\rawroom` on Windows). Prebuilt binaries cover Linux, macOS,
Windows and FreeBSD on amd64 and arm64.

| variable | effect |
|---|---|
| `RAWROOM_BIN` | run this rawroom binary instead of downloading one |
| `RAWROOM_CACHE_DIR` | where downloaded binaries are kept |
| `RAWROOM_DOWNLOAD_URL` | base URL of the release files (a mirror) |

Documentation, other install methods and the source are on
[GitHub](https://github.com/lostsh/rawroom). MIT licence.
