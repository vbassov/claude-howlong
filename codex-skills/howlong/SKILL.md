---
name: howlong
description: Estimate how long a Codex task will take in active working minutes, using this machine's local Codex history. Use when asked for a duration, ETA, or scenario estimate before implementing work.
---

Estimate in the current Codex session. Resolve the plugin root two directories above this SKILL.md. Use the absolute launcher path and keep the project's working directory. Below, ATE means `sh "<plugin root>/bin/ate" codex` on macOS/Linux or `& "<plugin root>/bin/ate.ps1" codex` in PowerShell. Pass arguments after codex. Never use the Claude installer.

1. Identify the actual project directory and inspect relevant files, test commands and likely unknowns. Run `ATE history -project "<absolute project path>"` for comparable past tasks. Do not expose private prompts or tool outputs. Count only work remaining after estimation.
2. Build three scenarios (smooth, expected, rough) weighted by concrete unknowns. Count apply_patch calls as edits and added lines as write_lines. Count each shell invocation once under commands and runs, including shell reads and searches. Reserve reads/searches for dedicated tools. Include verification and likely fix loops. Use measured runtimes or defensible fallbacks for commands. Omit worker_model, worker_effort and start_context_tokens to use the current session. Estimate the current worker only.
3. Pipe a JSON object like the following to `ATE estimate -` on stdin. Replace all examples with task-specific counts. Use an absolute project path. List each command once and include its exact string in runs.

```json
{
  "project": "/path/to/project",
  "task": "Handle missing CSV columns",
  "task_type": "bugfix",
  "commands": [{"cmd":"go test ./...", "verify":true, "fallback_seconds":20}],
  "scenarios": [
    {"name":"smooth","weight":0.3,"edits":1,"write_lines":12,"runs":{"go test ./...":1}},
    {"name":"expected","weight":0.5,"edits":2,"write_lines":35,"runs":{"go test ./...":1}},
    {"name":"rough","weight":0.2,"edits":4,"write_lines":65,"fix_loops":1,"runs":{"go test ./...":2}}
  ]
}
```

4. If rates are missing or the model has no match, run `ATE calibrate` and retry once. If still unavailable, explain what is missing. Do not invent a duration or substitute a different model.
5. Report the returned estimate ID verbatim, median and P10–P90 range in active minutes, key assumptions, and the verification plan. The ID links this session to its score. Exclude time waiting for approval. If the user requested only an estimate, wait for approval before implementing.
