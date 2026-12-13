# Privacy

Claude How Long runs on your own computer. It collects nothing and sends nothing about you or your work. Its only network access is downloading its own program from this project's GitHub Releases (see "Network" below).

## Network

The first time the add-on is used, and again after an update, it downloads one file: the program for your operating system and CPU, from this project's GitHub Releases. It checks the file against a SHA-256 checksum that ships inside the plugin before using it, and refuses it if it differs. The request carries no data from your machine; like any download, GitHub sees your IP address. Nothing else ever uses the network.

## What it reads

- Claude Code's local session transcripts in `~/.claude/projects/` (to measure how long model turns, tools and commands take on your machine, and to score past estimates).
- With `ate install` only: your `~/.claude/settings.json` and `~/.claude/CLAUDE.md`, to add or remove its own Stop hook and its marked "Time estimates" section.

## What it writes

- `~/.claude/claude-howlong/`: the program, your measured rates (`rates.json`), a small database (`ate.db`) with your estimates, their scores, the run times of long jobs you record and an index of your past requests, and a log (`autoscore.log`). These files contain timings, tool-call counts, task summaries you asked about, and the first line of past requests (shown by `ate history`). They never leave your machine.
- With `ate install` only: the agent and command files in `~/.claude/agents/` and `~/.claude/commands/`, the hook entry in `~/.claude/settings.json` (a backup is kept as `settings.json.bak`), and the marked section in `~/.claude/CLAUDE.md`.

## Removing it

- Plugin: `/plugin uninstall howlong`, then delete `~/.claude/claude-howlong/` if you want your history gone too.
- `ate install`: `ate uninstall -purge` removes everything it added, including the data folder.

Questions: [open an issue](https://github.com/vbassov/claude-howlong/issues).
