# Changelog

## 1.2.0 — Codex support

How Long now estimates active working time in both Codex and Claude Code. Both clients use the same executable. Each learns from its own local sessions and keeps separate rates, estimates and scores. Existing Claude Code installations keep their settings and history.

### Install in Codex

```sh
codex plugin marketplace add vbassov/claude-howlong
codex plugin add howlong@howlong
```

Review the SessionStart and Stop hooks in Settings → Hooks or `/hooks`, then start a new thread. Ask the **howlong** skill for an estimate and continue the task in that thread.

### Added

- Codex rollout parsing for current and older token usage events, shell commands, patches, parallel calls and interrupted tasks.
- Automatic selection of the active thread's model, reasoning effort and context size.
- Background calibration and scoring. Showing an estimate alone does not count as completed work.
- Tests covering rollout parsing and the full path from calibration through repeated Stop events.

### Limits

Codex needs local session files and at least 20 measured model requests per model. Named subagent scoring remains specific to Claude Code. The [installation guide](https://github.com/vbassov/claude-howlong#codex) covers local storage and diagnostics.
