---
description: Estimate AI execution time in this session before doing a task (no separate estimator session), then wait for approval. Use whenever you are about to tell the user how long something will take and the work continues in this session.
argument-hint: <task>
---

Estimate how long you will take to execute this task: $ARGUMENTS

If you can't run shell commands here, or `~/.claude/claude-howlong/time-estimator.md` or the program `~/.claude/claude-howlong/bin/ate` (`ate.exe` on Windows) doesn't exist, say that claude-howlong runs only in Claude Code and has not been installed yet, and stop.

Read `~/.claude/claude-howlong/time-estimator.md` and follow its rules, Steps 0–4 and Output yourself, in this session, with two differences:
- You are the worker. Files you read now stay in your context, so count only the operations still needed after the estimate.
- Do not start implementing. Stop after the output and wait for my go.
