# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## What this is

claude-howlong: a Claude Code add-on that estimates how long a Claude Code worker will take on a task, measured in AI wall-clock time. The LLM only counts operations (reads, edits, fix loops, command runs) in 2–3 weighted scenarios. A Go program (`ate`) turns those counts into P10/P50/P90 minutes using rates measured from the user's own transcripts in `~/.claude/projects/**/*.jsonl`. `README.md` is the user-facing description. The module lives in `go/` (module path `claude-howlong`, internal import paths only).

## Plugin, installed copy and data

This folder is a **Claude Code plugin and its own marketplace**. The plugin is named `howlong`, the repository and the data folder `claude-howlong`: Anthropic reserves plugin names that start with `claude-`, and `claude plugin validate` refuses them. Files (`.claude-plugin/plugin.json`, `.claude-plugin/marketplace.json` with `"source": "./"`, `hooks/hooks.json`, `agents/`, `commands/`, `bin/`). Check plugin changes with `claude plugin validate .` (this file sits in `.claude/` because a `CLAUDE.md` at a plugin root is a validation warning).

- **Plugin mode:** Claude Code loads the agent, the command and the hooks. The hooks run the launcher `bin/ate` (sh) or its twin `bin/ate.ps1`. The launcher runs the installed program `~/.claude/claude-howlong/bin/ate[.exe]`; if that is not the release listed in `bin/checksums.txt` it downloads the asset `ate_<version>_<os>_<arch>[.exe]` from GitHub Releases (`REPO=` in both launchers) and refuses it unless its SHA-256 matches the plugin's copy. SessionStart runs `ate sync` (agent text into the data folder, calibrate once, async) and a second, synchronous `echo` hook whose plain stdout Claude Code adds to the context: the rule "never state a duration from your own judgment; use the estimator" (a test keeps its text shell-neutral and its names equal to the agent and command); Stop runs `ate autoscore`.
- **Standalone mode:** `ate install [-no-hook] [-no-rule] [-no-calibrate]` copies the program to `~/.claude/claude-howlong/bin/`, writes `agents/time-estimator.md` and `commands/estimate-here.md` (embedded copies), registers the Stop hook in `settings.json` (backup `settings.json.bak`, the user's key order kept) and adds the marked `<!-- claude-howlong:start/end -->` rule to `~/.claude/CLAUDE.md`. `ate uninstall [-purge]` undoes exactly that; `go test ./internal/install` checks that install followed by uninstall gives the user's files back byte for byte.
- **Data folder** `~/.claude/claude-howlong/`: `rates.json` (one document, atomic rename; its `format` number forces a recalibration), `ate.db` (SQLite: estimates, scored rows, recorded jobs, request index), `autoscore.log`, `rates-cache.gob`, `calibrating.lock`, `bin/`, `time-estimator.md` (what `/estimate-here` reads).- The agent and command prompts call the **installed** program by fixed path. An edit to the Go code has no effect on them until `go build` and `ate install` (or a release) put the new binary there.
- Env overrides for trials: `ATE_DATA_DIR`, `ATE_PROJECTS_DIR`, `ATE_CLAUDE_DIR`, `ATE_RELEASE_BASE_URL` (launcher download folder; the checksum still applies). Never point trial runs at the real `~/.claude`.

The user never runs the program. They ask Claude how long something will take; the rule sends that to the agent, which answers "About N min, likely A–B min". After each turn the Stop hook re-scores the estimates of that session.

## Commands

```bash
cd go
go vet ./... && go test -count=1 ./...        # the whole suite (it never touches ~/.claude)
go test ./internal/score -run Concurrent -count=3
go build -o ate ./cmd/ate

ate estimate counts.json | ate estimate -     # P10/P50/P90 from scenario JSON; also -record-job NAME SECONDS, -jobs
ate calibrate [-days 60] [-nocache]           # parse transcripts -> rates.json
ate compare [-id E...] [-session F] [-until T] | -report | -invalidate ID... | -rescore [ID...]
ate history [-project P] [-everywhere] [-limit N] [-days N] [-noindex] [-stats] [WORD...]
ate backtest [-holdout 0.2] [-worst N] | -folds 5 -share 0.5 -bakeoff   # accuracy on your own history
ate autoscore                                 # the Stop hook (stdin: hook JSON); silent, always exits 0
ate sound [on|off|status|list|use NAME|test [NAME]]   # the end-of-work sound (the Stop hook plays it)
ate install | uninstall [-purge] | sync | version
```

`backtest` only reads. Run it before and after any change to the time model and compare "inside" and the interval score; `-bakeoff` compares the candidate models on rolling windows (about 40 s). History is limited by Claude Code's transcript cleanup (`cleanupPeriodDays`, 30 days by default).

Tests use temp folders: `cclog.ProjectsDir`, `cclog.DataDir` and `install.ClaudeDir` are package variables that tests point at `t.TempDir()`. Anything that opens the database must call `store.Reset()` in `t.Cleanup` (an open SQLite file blocks deleting the folder on Windows). Synthetic transcripts come from `internal/testkit`. CI (`.github/workflows/tests.yml`) runs vet and tests on Linux, macOS and Windows, so keep paths OS-neutral. `.github/workflows/release.yml` builds six binaries on a `v*` tag, publishes them and commits `bin/checksums.txt`.

## Architecture

Data flow: transcripts → `rates.Measure` (+ `backtest.Replay` for the speed spread and the regression) → `rates.json` → `estimate.Run` (+ scenario JSON from the agent, anchored on `ate history`) → `estimates` table → Stop hook `score.Hook` / `ate compare` (re-read transcripts after the task) → `actuals` table → `estimate.Learn` (self-correcting ranges after 10 scored rows, from the newest 20) and `compare -report` (per-count bias the agent applies in Step 0).

- **`internal/cclog`** is the only package that knows the Claude Code transcript format: streamed assistant chunks merged by `requestId`, highest usage kept, tool time = gap from `tool_use` to `tool_result`, sidechain/subagent streams split out, `fastjson` for parsing, a per-file cache keyed by path, size and mtime. When Claude Code changes its log format, only this package should change; `ate calibrate` prints `FORMAT CHECK FAILED` when it stops recognizing turns or usage. Also: thresholds, tool categories, `CommandKeys`, `NormPath` (`C:\x`, `/c/x`, `/mnt/c/x` are one project), `RetryTracker` (a fix loop = a failed command, then an edit, then the same command again), `LooksFailed`, and the rule that user-type lines the user did not write become `system` events, never `human`.
- **`internal/measure`** turns events into requests and counts; `IsWork` says which calls count as work (task-list tools and the program's own path `.claude/claude-howlong` do not). `compare` and `backtest` both use it, so predicted and actual counts share definitions.
- **`internal/rates`** keeps per-model turn latencies by context bucket and effort, tool and command samples, tokens per line, calls per turn, fix-loop size. `Format` (now 3) is bumped when `rates.json` changes. Samples beyond the cap are thinned with deterministic order statistics (same result on every run).
- **`internal/model`** is the per-call Monte Carlo (`Simulate`, PCG from `math/rand/v2`, seeded) and the input schema (`input.go`). **`internal/regress`** is the ridge regression. **The shipped model is F2**: a ridge regression of log(minutes) (`RichLambda` 5) on the scenario counts, the per-call simulation's P50, its parts and spread, and the shape of the request; its spread comes from 400 forecast residuals stored in `rates.json` under `regression`. The per-call simulation times each distinct draw of counts with 100 simulations, F2 maps them to minutes, `Run` answers with `Simulations` = 20000 draws. M0 (per-call simulation × speed spread) stays as control and as fallback when there is too little history (`Result.Method` says `regression` or `per-call`). Known waits (`fixed_seconds`) are added after, unscaled.
- **Model change rule:** a change is accepted only if it beats M0 on the interval score in `-bakeoff`, keeps the inside rate between 78% and 88%, and its P50 error is no worse than the simple baseline. Note: F2 currently sits at 76–78% inside (target 80), accepted for its sharper ranges; the self-correction widens ranges when scored estimates miss.
- **`internal/estimate`**: `Run` (print and store an estimate), `Learn` (correction from the newest 20 final rows; `Correction` is its result), jobs, `LoadScored`/`LoadEstimates`. Two layers of measured correction, kept apart on purpose: the speed spread/regression residuals (the time model's own error, in `rates.json`) and the self-correction (mostly the agent's counting error, from scored rows). Records keep both the shown numbers (`p10/p50/p90`) and the model's own (`raw_*`); the correction learns from the raw ones.
- **`internal/score`**: window rules (`ResolveWindow`: the asking session until the next human message or the next estimate of the same worker; a named background agent's own transcript; unscored with a reason for multi-session work), `compare`, `Report`, `Rescore`, and the hook (`Hook`: finds estimate ids in the last 24 h, scores each, finalizes quiet open windows after 30 min, logs one line per change, recalibrates through a detached `ate calibrate -lock` when `rates.json` is a day old or in an older format). Row statuses: final, open, unscored, invalid. An invalid mark survives re-scoring; a final row is never redone. **Window start** (`measure.WorkStart`): the user's first message after the estimate is the "go" and starts the window; only a modifying call (Edit/Write...) before it moves the start back to the estimate. Reads, searches and commands right after an estimate (measuring, looking around) do not, or the go would look like a new request and close the window at once. **Sound** (`score/sound.go`, `WorkTurnEnded`): at the end of `Hook`, if the session has a `session`-worker estimate whose work has begun (`measure.WorkBegun`), whose window is still open and that has run 15 s, `PlaySound` plays `internal/notify` (three WAVs embedded from `notify/sounds/`, generated by a throwaway synth program, written to the data folder's `sounds/` and played by per-OS `playFile`; Windows `PlaySoundW`, no cgo). `ate sound on|off|test`, `ATE_SOUND=off`, and the `sound.off` file in the data folder switch it. Tests replace `PlaySound`; a test must never make a sound.
- **`internal/store`**: SQLite (`modernc.org/sqlite`, pure Go). Rows are JSON text next to the columns that are queried, so the row types stay in `estimate`/`score`/`history`. `seq` is the order: replacing a scored row moves it to the end, marking invalid keeps its place. Writes that read first go through `BEGIN IMMEDIATE`.
- **`internal/history`**: past requests with real minutes and counts (the agent's anchor), served from the `files` table keyed by path, size and mtime.
- **`internal/install`**: the installer, an ordered-JSON reader/writer for `settings.json`, and the embedded agent and command text (`assets/`, which `plugin_test.go` keeps equal to `agents/` and `commands/`: copy the plugin file over the asset after editing).
- **`cmd/ate`** holds flags only.

## Coupling to keep in sync

- The input JSON schema documented in `agents/time-estimator.md` Step 3 (scenario fields, `runs`, `tools`, `background`, `commands[].verify`, `fallback_seconds`, `fixed_seconds`/`remaining_seconds` and `job`, `worker`, the `task_type` values) must match `internal/model/input.go` and `score.ResolveWindow`.
- The bias thresholds in the agent prompt (Step 0: 5+ comparisons, bias >1.3 or <0.7) read the output of `ate compare -report`. The agent's answer line copies `ate estimate`'s `P10 | P50 | P90` line (already corrected) and its `Track record:` line; Step 1 calls `ate history`. Keep those output formats and the prompt in step. `TestTheAgentOnlyNamesCommandsTheProgramHas` fails when the prompt names a subcommand that does not exist.
- The agent's rules are part of the design: it never states minutes that did not come from `ate estimate`, never uses human effort or complexity as a basis for time, and puts uncertainty only into the scenarios (no safety multipliers). `compare` reinforces this ("Fix the counting rule, not a multiplier").
- Both launchers name the same `REPO`, and `hooks/hooks.json` follows Anthropic's directory rules (only `${CLAUDE_PLUGIN_ROOT}`, no command substitution, no wildcards, `async` true). `bin/ate` must stay LF and executable in git (`.gitattributes`, CI check).
- A release: bump `version` in `.claude-plugin/plugin.json`, tag `vX.Y.Z` with the same number.
