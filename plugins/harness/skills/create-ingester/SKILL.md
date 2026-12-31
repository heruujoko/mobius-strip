---
name: create-ingester
description: Use when a user wants to create an ingester for a source of problems in Mobius.
---

# Create an ingester

Ask one question at a time: which source to read; which CLI reads it and whether it is logged in; what counts as a problem; what to skip; and how often to check.

Warn that the ingester can read whatever the CLI login can access, including private data. Never store tokens in ingester files.

1. Run `mobius ingester new <name>` to create the disabled template.
2. Edit both generated files for the source, scope, problem criteria, exclusions, and schedule. Propose the smallest set of allowed commands, prefer read-only commands, and explain what every allowed command does.
3. Run `mobius ingester test <name>` and show the results. The test uses Claude quota but saves no problems.
4. Enable the ingester only when the user says to do so.
