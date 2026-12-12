# opencode-console

Go port of the Pi extension shipped by `@opencode/console` (`pi-extension.js`).
It connects a PiG session to an OpenCode Console workspace, so the session uses
the workspace's models, MCP servers, instructions and skills, and its tool calls
follow the workspace's policies.

## What it does

- Registers the workspace's `opencode` and `opencode-go` model catalogs with Pi.
  Models stream through PiG's own API implementations; the CLI provides the
  catalog, base URLs, headers and access token.
- Adds the workspace instructions as the `opencode_workspace_instructions`
  system-prompt section.
- Fetches workspace skills into `<data>/pi/skills` and contributes that path
  through `resources_discover`.
- Registers the workspace's remote MCP servers with their headers.
- Enforces workspace policies for tool calls, `user_bash`, `/skill:<name>`,
  provider use and cache warming through `opencode-console check`.
- Provides `console_watch_watch`, `console_watch_unwatch`,
  `console_watch_watches` and `console_watch_events` for Slack, GitHub and MCP
  server events, and starts watches after `gh pr create` and `artifact share`.
  Updates are delivered on the next turn/tool boundary; the Node extension's
  WebSocket listener also wakes a fully idle session.
- Adds `/opencode-console` to refresh the workspace now.

The workspace parts apply only while the session runs a provider the workspace
serves: `opencode`, `opencode-go`, or one named in its model catalog. A session
on another provider gets no `opencode_workspace_instructions` section, no skill
filtering and no policy `check`, and its turn start does not refresh the
workspace.

Session start reads the cached workspace from local files only, so it never
waits on the CLI or the network. The first turn on a workspace provider
refreshes the snapshot before the request; `/opencode-console` refreshes it on
demand.

## State

The extension reads the same files as the CLI:

- `$XDG_DATA_HOME/opencode-console/credential.json`
- `$XDG_CACHE_HOME/opencode-console/config.json`
- `$XDG_CACHE_HOME/opencode-console/pi-models.json`
- `$XDG_DATA_HOME/opencode-console/pi/skills/`

`OPENCODE_API_KEY` and `OPENCODE_CONSOLE_SERVER` work as they do for the CLI.
`OPENCODE_CONSOLE_CLI` can point at a specific CLI executable or
`.../cli/index.js`.
