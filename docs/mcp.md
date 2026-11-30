# pixclia MCP server

`pixclia mcp` serves the [Model Context Protocol](https://modelcontextprotocol.io) over stdio. It speaks JSON-RPC 2.0
with one message per line and supports protocol versions 2025-11-25, 2025-06-18, 2025-03-26 and 2024-11-05. It
implements `initialize`, `ping`, `tools/list` and `tools/call`, and accepts the `notifications/*` messages. Requests
run concurrently, so a ping is answered even while a long batch is running.

## Configure

`npx -y pixclia mcp` runs the server on any machine with Node 18+: the npm package downloads the matching pixclia
binary once (checked against the release checksums) and starts it. With pixclia installed, `pixclia mcp` does the same.

Claude Code, as a plugin (MCP server plus the pixclia skill):

```text
/plugin install pixclia --marketplace lostsh/pixclia
```

or the MCP server alone:

```sh
claude mcp add pixclia -- npx -y pixclia mcp
```

Claude Desktop (`claude_desktop_config.json`), a project `.mcp.json`, or any other MCP client:

```json
{
  "mcpServers": {
    "pixclia": { "command": "npx", "args": ["-y", "pixclia", "mcp"] }
  }
}
```

With pixclia installed, use `"command": "pixclia", "args": ["mcp"]` instead (give the full path if it is not on the
`PATH` the client uses). The server is listed in the [MCP Registry](https://registry.modelcontextprotocol.io) as
`io.github.lostsh/pixclia`.

## Tools

| tool | does | key arguments |
|---|---|---|
| `info` | metadata from headers (format, size, orientation, ICC/colour space, JPEG quality, EXIF, raw) | `inputs[]` |
| `analyze` | exposure, clipping, cast, saturation, sharpness, noise, dominant colours, skin, hints | `input`, `max_dim`, `face`, `no_skin` |
| `auto` | solve a look; returns a recipe, optionally saves and renders it | `input`, `look`, `targets`, `face`, `detect_skin`, `style`, `save_recipe`, `render_output` |
| `edit` | apply a recipe to one picture | `input`, `output`, `recipe` (object or path), `params`, `dry_run` |
| `batch` | apply a recipe to many pictures | `inputs[]`, `out_dir`, `name`, `recipe`, `jobs[]`, `parallel`, `dry_run` |
| `preview` | fast small render (uses the embedded raw preview when there are no edits) | `input`, `output`, `max`, `recipe`, `params` |
| `contact_sheet` | labelled grid of many pictures | `inputs[]`, `output`, `cell`, `cols`, `label`, `title` |
| `compare` | MAE, ΔE and mean colours of two images | `a`, `b` |
| `list_params` | every parameter with its range, default and meaning, plus the looks | |
| `schema` | JSON Schema of recipes and batch files | |
| `lut_apply` | apply a LUT file with an amount | `input`, `output`, `lut`, `amount`, `interp` |

Tool results are small JSON objects, given both as text and as `structuredContent`, and they include the output paths.
Images are never sent back unless you ask. With `return_preview: true`, the tools that write an image (`edit`,
`preview`, `auto` with `render_output`, `contact_sheet`, `lut_apply`) add a small JPEG as `image` content. That image
is 768 px on its long edge, or 1536 px for contact sheets.

When a tool fails, it returns `isError: true` and its text is `{"error":{"code","message","hint"}}`, with the same codes
as the CLI. Read the hint and correct the arguments.
