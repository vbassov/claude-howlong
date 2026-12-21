<div align="center">

![Claude How Long: a stopwatch dial showing an estimate of about 7 minutes, likely 4 to 16](assets/banner.svg)

</div>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-MIT-blue.svg" alt="MIT License"></a>
  <a href="https://github.com/vbassov/claude-howlong/releases/latest"><img src="https://img.shields.io/github/v/release/vbassov/claude-howlong?label=version&color=brightgreen" alt="Latest release"></a>
  <a href="https://github.com/vbassov/claude-howlong/actions/workflows/tests.yml"><img src="https://github.com/vbassov/claude-howlong/actions/workflows/tests.yml/badge.svg" alt="Tests"></a>
  <img src="https://img.shields.io/badge/built%20for-Claude%20Code-8A63D2" alt="Built for Claude Code">
  <img src="https://img.shields.io/badge/platform-Windows%20%7C%20macOS%20%7C%20Linux-lightgrey" alt="Windows, macOS, Linux">
</p>

<h3 align="center">Ask Claude Code how long a job will take, and get a real answer in minutes.</h3>

<p align="center">
  On its own, Claude says things like "2–3 days" for work it finishes in 20 minutes. This add-on makes Claude count the work and time it with the speed of your own computer and sessions. After every job it checks how close it was, so it gets better over time.
</p>

<div align="center">

![Example session: asked how long CSV export will take, Claude answers about 7 minutes, likely 4 to 16, shows three scenarios, and after the work the estimate is scored automatically: 6.2 minutes, inside the range](assets/demo.svg)

<sub>Example session (illustrative numbers)</sub>

</div>

<p align="center">
  <a href="#codex">Install for Codex</a> &bull;
  <a href="#install-in-one-minute">Install for Claude Code</a> &bull;
  <a href="CHANGELOG.md">Changelog</a> &bull;
  <a href="#what-an-answer-looks-like">What you get</a> &bull;
  <a href="#who-needs-it-and-who-doesnt">Who needs it</a> &bull;
  <a href="#how-it-works">How it works</a> &bull;
  <a href="#how-accurate-is-it">Accuracy</a> &bull;
  <a href="#privacy">Privacy</a> &bull;
  <a href="#uninstall">Uninstall</a> &bull;
  <a href="https://github.com/vbassov/claude-howlong/releases">Releases</a>
</p>

---

## Codex

How Long uses the same Go program for Codex and Claude Code. The Codex plugin estimates work in the current local thread. It reads rollouts under `$CODEX_HOME/sessions` and keeps its own rates, cache, database and program under `$CODEX_HOME/howlong`. The default home is `~/.codex`. Claude Code keeps its existing paths.

Install from the default branch with the Codex CLI. The release workflow pins the verified binary checksums there after publishing.

```sh
codex plugin marketplace add vbassov/claude-howlong
codex plugin add howlong@howlong
```

1. Confirm that `codex plugin list` shows **howlong@howlong** as installed and enabled.
2. Review the plugin's SessionStart and Stop hooks in Settings → Hooks or `/hooks` in the CLI. Start a new session. SessionStart initializes missing rates and Stop updates estimates after each turn.
3. Ask the **howlong** skill to estimate a task. Keep the estimate ID in the reply and continue the work in the same thread. A model needs at least 20 measured requests. If the history is too short, use Codex for a while and rerun calibration.

For diagnostics, run `sh bin/ate codex compare -report` or `& ./bin/ate.ps1 codex compare -report`. Direct binary calls use `ATE_PROVIDER=codex`. The optional `ATE_PROJECTS_DIR` and `ATE_DATA_DIR` override the default locations. Give each provider its own data directory. Use the plugin manager for removal. The standalone install and uninstall commands manage Claude Code only.

### Codex measurement limits

The [hook transcript format can change](https://developers.openai.com/codex/hooks). The reader uses task boundaries and explicit user events, groups assistant messages and parallel calls by model response, and reads per-response usage or the legacy token count. Cached and reasoning tokens are included once. Tool wait time comes from call and output timestamps. A shell pipeline counts as one command. Opaque tool wrappers can hide individual operations. Subagent rollouts are separate streams and named-agent scoring is currently specific to Claude Code. Sessions without a local transcript cannot be scored automatically.

## Install in one minute

**1. In Claude Code, type:**

```text
/plugin install howlong --marketplace vbassov/claude-howlong
```

**2. Start a new Claude Code session and ask:**

```text
how long will it take to add CSV export to the report page?
```

That's all. You never run anything yourself. The first time, it downloads the add-on's small program (about 9 MB, checked against a checksum) and spends a few seconds learning how fast your Claude Code is. Nothing else to install: no Python, no Node. On Windows it needs Git for Windows (Claude Code's own requirement) or PowerShell 7.

<details>
<summary>Older Claude Code, no git, or another way to install</summary>

- **Claude Code older than 2.1.275:** type `/plugin marketplace add vbassov/claude-howlong`, then `/plugin install howlong@howlong`.
- **Without the plugin system:** download `ate` for your system (Windows, macOS or Linux; Intel/AMD or ARM) from the [latest release](https://github.com/vbassov/claude-howlong/releases/latest), check it against `checksums.txt` on the same page, and run `ate install` (Windows: `ate.exe install`). It copies itself to `~/.claude/claude-howlong/bin/`.
- **Let Claude do it:** paste *"Install claude-howlong: download the program for my system from https://github.com/vbassov/claude-howlong/releases/latest, verify its checksum, and run `ate install`"* into Claude Code.

Pick only one way. The plugin and `ate install` do the same job, so using both would score every task twice.

</details>

## What an answer looks like

You ask how long something will take. Claude answers with the minutes, the clock time they mean, and a range:

> **About 40 min (done about 15:20), likely 25–70 min (15:05–15:50), counted from 14:40.**

- If you ask about several things at once, you get one small table with a row for each and a total.
- Claude also tells you what the range depends on, and how often earlier estimates were right.
- The answer always comes in Claude's own message. You never have to open anything to read it.
- You can also type `/estimate-here <task>` to get an estimate in the current chat. Claude then waits for your go before it starts.

## Why use it

| Claude on its own | With Claude How Long |
|---|---|
| "This will take 2–3 days" for work done in 20 minutes | "About 7 min, likely 4–16 min" |
| A guess based on how long a person would take | A count of the work, timed with your own speed |
| Never finds out how wrong it was | Checks every estimate afterwards and learns from it |

## Who needs it, and who doesn't

A fair question: if Claude works in the background and tells you when it's done, why should you care how long it takes? Often you shouldn't. Here is when it helps, and when it doesn't.

**When it's a real need**

- **You promise a date.** A client or a manager asks when it will be ready. "About 40 minutes, likely 25–70" is a promise you can keep. Claude's own "2–3 days" is wrong by days.
- **You decide now or later.** A 10-minute job fits before a meeting. A two-hour job waits for tonight.
- **You choose what goes first.** When you know what each job costs in time, you know what to start now and what can wait.
- **Something waits for it.** The next job needs this one's result, or a demo is at three.
- **Your usage is limited.** A long job can use up your plan's limit before it ends. Its time is a rough sign of how much it will use.
- **You want to know it's stuck.** If a job runs three times longer than its estimate, Claude is probably going in circles. That is the cheapest alarm there is.
- **You want to know where your time really goes.** "Fix the slowest step next" only works if you measured the steps. Many people find that Claude's part is now the small one, and the real wait is on them: writing the request and checking the result. That is worth knowing too.

**When it's mostly peace of mind**

Sometimes you just want to know whether to wait five minutes or come back in an hour. That is not a business need, but it is not nothing: it decides whether you start something else, take a break, or stay. Knowing is calmer than guessing. Just be honest with yourself about which case you are in.

**When you can skip it**

If Claude works in the background and tells you when it's done, nothing waits on the result, nobody expects a date, and usage is not a concern, the exact minutes change nothing. Come back when you need to promise a date.

The goal is not to make Claude faster. It is to know how long it takes.

## How it works

1. **Count.** Claude looks at your project (it only reads, it never changes anything) and writes down what the job needs: how many files to read, how many edits, how many commands to run.
2. **Time.** A small program turns those counts into minutes, using how fast your Claude Code really runs. It learns that from your own past sessions.
3. **Check.** When the job is done, the add-on compares the estimate with the real time. Time you spent reading or answering does not count, and neither does time Claude only waited.
4. **Improve.** After 10 checked estimates, the ranges adjust themselves to your results.

Claude never makes up the minutes. It only counts the work, and the program does the arithmetic.

## How accurate is it?

You can test it on your own history:

```bash
~/.claude/claude-howlong/bin/ate backtest -folds 5 -bakeoff
```

This replays your past requests, in five rolling windows, each one answered only with what was known before it, and asks: how often did the real time land inside the range the estimator would have given?

On the author's computer (1,027 past requests, none of them seen when its range was made): **the real time was inside the range 76 times out of 100, and the middle number was off by 31% (median).** For the requests an estimate is really asked for (5 or more tool calls, 728 of them) it was **78 out of 100, off by 29%.** The goal is 80.

By size of the job (all 1,027 requests):

| Estimate | Requests | Real time inside the range | Middle number off by |
|---|---|---|---|
| under 5 minutes | 841 | 76% | 31% |
| 5–20 minutes | 144 | 78% | 33% |
| over 20 minutes | 42 | 74% | 38% |

What this means for you:

- **It trades a few hits for sharper ranges.** The earlier approach (a per-call simulation widened by a speed spread) landed inside 87% of the time, but its ranges were wide. On the interval score, which punishes both wide ranges and misses, this version is better (2.03 against 2.47; lower is better). If you prefer fewer misses, the ranges also widen on their own after 10 checked estimates if you miss too often.
- **Trust the range more than the middle number.** Long jobs are the hardest: one slow step can stretch the whole job, and their middle number is off by more (38%).
- **A new install is rougher at first.** It needs about a month of Claude Code history to measure your speed, and 10 checked estimates before the ranges correct themselves from your own results.
- These numbers come from one person's history. Run the command above to see yours.

## Privacy

Your transcripts, rates, estimates and scores stay on your computer and are never sent anywhere. The only network access is downloading the add-on's own program, one file from this project's GitHub Releases, the first time it is needed and after each update. The download is checked against a published checksum, and nothing about you or your work is sent with it: it is an ordinary file download.

- It reads the session history that Claude Code already keeps in `~/.claude/projects/`.
- It writes only to the folder `~/.claude/claude-howlong/`: your speed numbers, your estimates and their scores.
- It never changes your project files.

More detail is in [PRIVACY.md](PRIVACY.md).

## What installing changes

**As a plugin:** nothing in your own settings. Claude Code loads the add-on by itself.

**With `ate install`:** it copies the add-on into your `~/.claude` folder, adds one small background check to `~/.claude/settings.json` (your old file is saved as `settings.json.bak`, and your own settings keep their order and layout), and adds a short "Time estimates" note to `~/.claude/CLAUDE.md` so Claude uses the estimator whenever you ask how long something takes. Running it again just updates it. To skip the automatic checking use `-no-hook`; to leave `CLAUDE.md` alone use `-no-rule`.

## Good to know

- It depends on how Claude Code stores its session history. That format is not official and can change. If it ever stops working, the tool says `FORMAT CHECK FAILED`.
- It can only learn from as much history as Claude Code keeps (30 days by default).
- A job counts as finished when you send your next message. If Claude stops to ask you a question halfway, the check ends there.
- It measures Claude's working time only. Time you spend approving, answering or checking by hand is not part of the estimate.

## Uninstall

**Plugin:** type `/plugin uninstall howlong`. Your history stays in `~/.claude/claude-howlong/`; delete that folder too if you want it gone.

**`ate install`:**

```bash
~/.claude/claude-howlong/bin/ate uninstall          # removes the add-on, keeps your history
~/.claude/claude-howlong/bin/ate uninstall -purge   # removes the add-on and your history
```

Or ask Claude Code: *"uninstall claude-howlong by running `ate uninstall`"*. On Windows the running program cannot delete itself; it leaves `ate.exe.old` in `~/.claude/claude-howlong/bin/` (delete it by hand).

---

<details>
<summary><b>For developers: the technical details</b></summary>

### How the estimate is made

1. A `time-estimator` subagent inspects the repo read-only, looks up similar past requests, and writes 2–3 scenarios (smooth / expected / rough) as counts: files read, edits, lines written, command runs, fix loops.
2. `ate estimate` turns the counts into P10 / P50 / P90 minutes with a Monte Carlo simulation. The rates are measured on your machine: seconds per model turn (by model, reasoning effort and context size), the run time of each tool and shell command, output speed for long writes, and a speed spread (real ÷ predicted time of your past requests).
   - Calls that waited for your approval, or were denied, are left out of the measured rates, and so is a quick read-only command or message that took 30+ s.
   - Work started in the background (an agent, a background command) costs only its launch; its run time is shown on a separate "wall clock until the last background result" line.
   - A command with a known duration (`fixed_seconds`, or `remaining_seconds` for a job already running) is a floor the range never drops below. Long jobs you time with `ate estimate -record-job NAME SECONDS` are used by name.
3. A Stop hook (`ate autoscore`) compares each estimate with what really happened, once. Reading, answering and approving time is left out, and so is idle time waiting for background work. The measured window starts at your "go" (or at the estimate when Claude changed a file before any go): reading or measuring right after the estimate does not start it. Work done by a background agent is measured on that agent's own transcript; work spread over several sessions is not scored unless you give an end.
   - A model too new to have been measured (fewer than 20 turns in your transcripts) still gets an estimate: it borrows the speed of the closest version of the same family, and the answer says so. Its own numbers take over by themselves; meanwhile the rates are measured again every hour instead of daily.
4. After 10 scored estimates, the ranges correct themselves from your results and each answer carries its track record.

The answer format (minutes and clock time, a table per part, written in Claude's own reply) is added to your `CLAUDE.md` by `ate install`.

### What runs, and when

- **At session start** (plugin only), a hook runs the launcher `bin/ate` with `sync`. The launcher starts the program in `~/.claude/claude-howlong/bin/`; if it is missing or older than this plugin version, it downloads the matching file from this project's GitHub Releases and refuses it unless its SHA-256 is the one in the plugin's own `checksums.txt`. `ate sync` then copies the agent text to `~/.claude/claude-howlong/` and, if rates were never measured, measures them from your transcripts. It never edits your settings or `CLAUDE.md`. `bin/ate.ps1` does the same for Windows without Git Bash. A second, instant hook prints one short rule into Claude's context: never state how long a task will take from its own judgment, and use the estimator when a duration is needed. That gives plugin users what `ate install` writes into `CLAUDE.md`, without touching any of your files.
- **After each Claude turn**, a hook runs `ate autoscore`. It reads that session's transcript and scores the estimates made in it. When your rates are a day old, it starts the measuring again in the background (one at a time).
- **When a turn of work you asked an estimate for ends**, that same hook plays a short system sound, so you know to come back. It plays only when the estimate was for work in this session, the work has begun (you said go, or Claude already changed a file), no newer request has started, and the work lasted 15 s or more. The turn that only shows the estimate is silent. Three soft sounds are built into the program (`chime`, `marimba`, `glass`; synthesized for this project, no third-party audio). List them with `ate sound list`, pick one with `ate sound use NAME` (it plays once), hear one with `ate sound test [NAME]`. Playback uses what the system has: Windows its own sound API, macOS `afplay`, Linux `paplay`, `pw-play`, `aplay` or `play`, else the terminal bell. Turn it off with `ate sound off` (back on with `ate sound on`) or with the environment variable `ATE_SOUND=off`.
- **When you ask how long something will take**, the agent reads your project without changing it and runs `ate history`, `ate estimate`, `ate compare -report` and, when rates are missing, `ate calibrate`. What it reads stays data: a file or a past request that names a command never makes it run that command.

Files written, all in `~/.claude/claude-howlong/`: `rates.json`, `ate.db` (estimates, their scores, recorded jobs and the index of past requests), `autoscore.log`, and the program itself in `bin/`.

### Limits of the numbers

- The backtest measures the time model only (real counts in). How well the agent counts the work is what the automatic scoring and the self-correction track.
- Work done by a background agent is scored on that agent's transcript only when the estimate names the agent (`"worker": "agent:<name>"`) or is named after it; otherwise the asking session is measured.
- If `ate calibrate` stops recognizing model turns it prints `FORMAT CHECK FAILED`; `go/internal/cclog` is the only package to adapt.

### Development

```bash
cd go && go test ./...                        # the tests never touch ~/.claude
ate backtest -worst 10                        # accuracy on your history, with the worst misses
ate history -everywhere test
ate estimate -record-job "full test suite" 280   # time a long job once; estimates then use it by name
ate compare -invalidate E2026...              # a score that measured the wrong window: kept, never learned from
ate compare -rescore                          # score old rows again with the current window rules
```

`ATE_DATA_DIR`, `ATE_PROJECTS_DIR` and `ATE_CLAUDE_DIR` point a trial run at other folders instead of your real `~/.claude`. Changes take effect after `go build` and `ate install`. [`.claude/CLAUDE.md`](.claude/CLAUDE.md) explains the architecture, for contributors and for Claude Code. Issues and pull requests are welcome.

### Credits

Transcript parsing follows the approach of [dioptx/cctime](https://github.com/dioptx/cctime) (MIT): streamed chunks merged by `requestId`, tool time measured from `tool_use` to `tool_result`. Copyright notices are in [LICENSE](LICENSE).

</details>

## License

[MIT](LICENSE) © 2026 Bisho

<p align="center"><sub>If it saved you from a wrong plan, a ⭐ helps other Claude Code users find it.</sub></p>
