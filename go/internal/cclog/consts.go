// Package cclog reads Claude Code transcripts (~/.claude/projects/**/*.jsonl) and classifies what is in them.
//
// It is the only package that knows the transcript format. Streamed
// assistant chunks are merged by requestId with the highest usage kept, tool time is the gap from tool_use to
// tool_result, subagent (sidechain) streams are split out, and user-type lines the user did not write become
// system events.
package cclog

// ParserVersion changes whenever what the parser emits for the same bytes changes. Caches key on it.
const ParserVersion = 1

// Thresholds shared by calibration, scoring and the backtest.
const (
	StallSeconds        = 900  // a model turn longer than this is a stall or sleep, not work
	LongToolMaxSeconds  = 3600 // shell commands, subagents, web/MCP tools: longer runs are outliers
	QuickToolMaxSeconds = 30   // Read/Grep/Edit taking longer = waited for a human approval
	BigWriteLines       = 30   // a turn writing this many lines is timed by output speed, not the turn pool
	ResultTextChars     = 3000 // tail of each tool result kept, to spot failures a pipe hid from the exit code
	HumanTextChars      = 300  // start of each typed message kept
)

func setOf(items ...string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, s := range items {
		m[s] = true
	}
	return m
}

func union(sets ...map[string]bool) map[string]bool {
	m := map[string]bool{}
	for _, s := range sets {
		for k := range s {
			m[k] = true
		}
	}
	return m
}

// Tool name sets.
var (
	HumanTools  = setOf("AskUserQuestion", "ExitPlanMode", "EnterPlanMode")
	ReadTools   = setOf("Read")
	SearchTools = setOf("Grep", "Glob", "LS")
	EditTools   = setOf("Edit", "Write", "MultiEdit", "NotebookEdit")
	QuickTools  = union(ReadTools, SearchTools, EditTools)
	// BookkeepingTools do no project work.
	BookkeepingTools = setOf("TaskCreate", "TaskUpdate", "TaskList", "TaskGet", "TodoWrite", "ToolSearch")
	// CoordinationTools are Claude Code's own: messages, agent lists, stopping a task, loading a skill. They
	// return at once, yet about a quarter of their logged calls took minutes (a queued call, a slow hook).
	CoordinationTools = setOf("SendMessage", "ListAgents", "TaskStop", "TaskOutput", "KillShell", "BashOutput", "Skill",
		"SubagentHandback", "EnterWorktree", "ExitWorktree", "CronCreate", "CronList", "CronDelete")
	// InstantTools take well under a second: a longer gap means they waited.
	InstantTools = union(QuickTools, BookkeepingTools, CoordinationTools)
	// ToolAliases: the subagent tool was renamed between versions.
	ToolAliases = map[string]string{"Task": "Agent", "Agent": "Task"}
)

// Read-only shell utilities that finish in well under a second.
var (
	QuickCommandWords = setOf("ls", "dir", "cat", "head", "tail", "wc", "grep", "egrep", "fgrep", "rg", "sed", "awk", "cut",
		"sort", "uniq", "tr", "nl", "column", "file", "stat", "find", "echo", "printf", "pwd", "which",
		"type", "basename", "dirname", "realpath", "readlink", "date", "diff", "cmp", "test", "[", "true")
	QuickGitSubcommands = setOf("status", "log", "diff", "show", "branch", "rev-parse", "ls-files", "ls-tree", "blame",
		"remote", "tag", "describe", "shortlog", "cat-file", "config", "reflog", "merge-base", "grep")
)

// User-type lines that Claude Code writes itself, not the user.
var (
	SystemPrefixes = []string{"<task-notification>", "Another Claude session sent a message", "This session is being continued",
		"Base directory for this skill", "<local-command-stdout>", "<local-command-stderr>",
		"<local-command-caveat>", "<bash-stdout>", "<bash-stderr>"}
	SystemOrigins = setOf("task-notification", "peer")
	// PromptedSources: a person answered a permission prompt for this call ("source" of the permissionDecision).
	PromptedSources = setOf("user_temporary", "user_reject")
)

// launchResultPrefixes: the tool_result text of a call that started background work. The session is free at
// once; the work ends at a later completion notice. Matched case-insensitively at the start of the text.
var launchResultPrefixes = []string{"command running in background", "async agent launched", "spawned successfully",
	"fork started", "workflow launched in background", "monitor started"}

// ToolCategory maps a tool name to the count field it belongs to.
func ToolCategory(name string) string {
	switch {
	case ReadTools[name]:
		return "reads"
	case SearchTools[name]:
		return "searches"
	case EditTools[name]:
		return "edits"
	case name == "Bash":
		return "commands"
	case BookkeepingTools[name]:
		return "bookkeeping"
	}
	return "other_calls"
}
