# pixclia (npm launcher)

This package runs [pixclia](https://github.com/lostsh/pixclia), a fast,
offline photo editor for scripts and AI agents, through `npx`:

```sh
npx -y pixclia edit IMG.CR3 -o out.jpg --resize 2048
npx -y pixclia mcp          # MCP server over stdio
```

MCP client configuration:

```json
{"mcpServers": {"pixclia": {"command": "npx", "args": ["-y", "pixclia", "mcp"]}}}
```

On first use the launcher downloads the pixclia binary of the same version
for your OS and CPU from the GitHub release, checks it against the
release's `checksums.txt`, and caches it (`~/.cache/pixclia`, or
`%LOCALAPPDATA%\pixclia` on Windows). Prebuilt binaries cover Linux, macOS,
Windows and FreeBSD on amd64 and arm64.

| variable | effect |
|---|---|
| `PIXCLIA_BIN` | run this pixclia binary instead of downloading one |
| `PIXCLIA_CACHE_DIR` | where downloaded binaries are kept |
| `PIXCLIA_DOWNLOAD_URL` | base URL of the release files (a mirror) |

Documentation, other install methods and the source are on
[GitHub](https://github.com/lostsh/pixclia). MIT licence.
