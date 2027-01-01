---
name: create-ingester
description: Use when a user wants to create an ingester for a source of problems in Mobius.
---

# Create an ingester

Ask one question at a time: which source to read; whether it uses a CLI (`allowed_commands`) or a configured MCP server (`mcp_servers`) on the shared harness (`claude`, `codex`, or `agy`); what counts as a problem; and what to skip.

Warn that the ingester can read whatever the CLI login or MCP server can access, including private data. Never store tokens or secrets in ingester skill files.

1. Run `mobius ingester new <name>` to create `~/.mobius/ingester/<name>.md` and add `- [ ] [<name>](<name>.md)` under `## Sources` in `~/.mobius/ingester/AGENTS.md`.
2. Edit `~/.mobius/ingester/<name>.md` frontmatter (`allowed_commands`, `mcp_servers`, optional `allowed_tools`) and markdown instructions for the scope, problem criteria, and exclusions. Propose the smallest set of allowed commands or read-only MCP tools and explain what each does.
3. Run `mobius ingester test <name>` and show the results. The test uses quota on the configured harness (`~/.mobius/ingester/setting.toml`) but saves no problems.
4. Enable the ingester by checking `- [x] [<name>](<name>.md)` in `~/.mobius/ingester/AGENTS.md` only when the user says to do so.
