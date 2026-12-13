package cclog

// RetryTracker detects fix loops: a shell command fails, the worker edits something, the command runs again.
// Loop size = tool calls made between the failed run and its rerun. A rerun with no edit in between is a plain
// retry (flaky run, tweaked arguments), not a fix loop: it costs one more command run, which is already counted
// under commands. "Failed" includes a failure printed by a command whose exit status a pipe hid (LooksFailed).
type RetryTracker struct {
	calls    int
	edits    int
	pending  map[string]pendingCall
	failedAt map[string]failedCall // command key -> where it failed
}

type pendingCall struct {
	key     string
	call    int
	command string
}

type failedCall struct {
	call  int
	edits int
}

// NewRetryTracker returns an empty tracker.
func NewRetryTracker() *RetryTracker {
	return &RetryTracker{pending: map[string]pendingCall{}, failedAt: map[string]failedCall{}}
}

// OnCall registers a tool call. It returns the size of the fix loop this call completes, when it does.
func (r *RetryTracker) OnCall(t *Tool) (loop int, ok bool) {
	r.calls++
	if EditTools[t.Name] {
		r.edits++
	}
	if t.Name != "Bash" {
		return 0, false
	}
	key := ""
	if keys := CommandKeys(t.Command); len(keys) > 0 {
		key = keys[0]
	}
	r.pending[t.ID] = pendingCall{key: key, call: r.calls, command: t.Command}
	if f, found := r.failedAt[key]; found {
		delete(r.failedAt, key)
		if r.edits > f.edits {
			return r.calls - f.call - 1, true
		}
	}
	return 0, false
}

// OnResult registers the result of a call.
func (r *RetryTracker) OnResult(toolID string, isError bool, text string) {
	item, found := r.pending[toolID]
	if !found {
		return
	}
	delete(r.pending, toolID)
	if LooksFailed(item.command, isError, text) {
		// Edits made after the call but before its result (parallel calls) do not count as the fix.
		r.failedAt[item.key] = failedCall{call: item.call, edits: r.edits}
	}
}
