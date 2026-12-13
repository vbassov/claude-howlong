package cclog

import (
	"math"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/valyala/fastjson"

	"claude-howlong/internal/testkit"
)

func TestNormPath(t *testing.T) {
	for _, p := range []string{`C:\Users\X\Proj`, "C:/Users/X/Proj/", "/c/Users/X/Proj", "/mnt/c/Users/X/Proj"} {
		if got := NormPath(p); got != "c:/users/x/proj" {
			t.Errorf("NormPath(%q) = %q", p, got)
		}
	}
	for in, want := range map[string]string{"/c": "c:", "": "", "/mnt/data/x": "/mnt/data/x"} {
		if got := NormPath(in); got != want {
			t.Errorf("NormPath(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCommandKeys(t *testing.T) {
	cases := []struct {
		cmd  string
		want []string
	}{
		{"python -m pytest -q tests", []string{"python -m pytest", "python -m"}},
		{"cd /x && export A=1; FOO=1 BAR=2 npm run build", []string{"npm run build", "npm run"}},
		{`"python" run.py 2>&1`, []string{"python run.py"}},
		{"git log --oneline | head -5", []string{"git log --oneline", "git log"}},
		{"ls", []string{"ls"}},
		{"", nil},
		{"Python -I -c 'x'", []string{"python -i -c", "python -i"}},
	}
	for _, c := range cases {
		got := CommandKeys(c.cmd)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("CommandKeys(%q) = %q, want %q", c.cmd, got, c.want)
		}
	}
}

func parseValue(t *testing.T, s string) *fastjson.Value {
	t.Helper()
	var p fastjson.Parser
	v, err := p.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestWrittenLines(t *testing.T) {
	cases := map[string]int{
		`{"content":"a\nb\nc"}`: 3,
		`{"new_string":"x"}`:    1,
		`{"edits":[{"new_string":"a\nb"},{"new_string":"c"}]}`: 3,
		`{"new_source":"a\nb"}`:                                2,
		`{"new_string":""}`:                                    0,
		`"not a dict"`:                                         0,
	}
	for in, want := range cases {
		if got := WrittenLines(parseValue(t, in)); got != want {
			t.Errorf("WrittenLines(%s) = %d, want %d", in, got, want)
		}
	}
	if WrittenLines(nil) != 0 {
		t.Error("nil input must give 0")
	}
}

func TestToolCategory(t *testing.T) {
	want := map[string]string{"Read": "reads", "Glob": "searches", "MultiEdit": "edits", "Bash": "commands",
		"WebFetch": "other_calls", "TaskUpdate": "bookkeeping"}
	for name, cat := range want {
		if got := ToolCategory(name); got != cat {
			t.Errorf("ToolCategory(%q) = %q, want %q", name, got, cat)
		}
	}
}

func TestPipedFailures(t *testing.T) {
	failed := []string{
		"Ran 3 tests\n\nFAILED (failures=1)",
		"===== 1 failed, 4 passed in 0.2s =====",
		"Traceback (most recent call last):\n  File \"x.py\"\nKeyError: 'a'",
		"--- FAIL: TestX (0.00s)\nFAIL\tpkg 0.1s",
		"Tests:       2 failed, 10 passed, 12 total",
		"src/a.ts(3,1): error TS2304: Cannot find name 'x'.",
		"error[E0308]: mismatched types",
		"npm ERR! code ELIFECYCLE",
		"TypeError: undefined is not a function\n    at main (a.js:1:1)",
	}
	for _, text := range failed {
		if !LooksFailed("npm test 2>&1 | tail -20", false, text) {
			t.Errorf("should look failed: %q", text)
		}
	}
	for _, text := range []string{"Ran 3 tests\n\nOK (expected failures=2)", "===== 0 failed, 5 passed =====", "5 passing", "built in 2.1s", ""} {
		if LooksFailed("npm test | tail", false, text) {
			t.Errorf("should look fine: %q", text)
		}
	}
	if LooksFailed("python run.py", false, "Traceback (most recent call last):") || LooksFailed("a && b", false, "FAILED (failures=1)") {
		t.Error("an unmasked command trusts its exit status")
	}
	if !LooksFailed("python run.py", true, "") {
		t.Error("an error result is a failure")
	}
	for _, cmd := range []string{"pytest; echo done", "pytest || true"} {
		if !LooksFailed(cmd, false, "1 failed") {
			t.Errorf("masked by %q", cmd)
		}
	}
}

func TestQuickCommands(t *testing.T) {
	quick := []string{"ls -la", "git status", "git -C /x log --oneline | head", "cd /x && grep -rn foo . | sort | uniq",
		`echo "a && b; c"`, "for f in *; do cat $f; done", "if test -f x; then echo y; fi", "cat <<EOF\nnpm install\nEOF"}
	slow := []string{"npm install", "git commit -m x", "echo $(date)", "python run.py", "ls && make", "", "git push",
		"cat `which x`"}
	for _, c := range quick {
		if !IsQuickCommand(c) {
			t.Errorf("should be quick: %q", c)
		}
	}
	for _, c := range slow {
		if IsQuickCommand(c) {
			t.Errorf("should not be quick: %q", c)
		}
	}
}

func TestHeredocAndQuoted(t *testing.T) {
	cases := []struct{ in, heredoc, quoted string }{
		{"cat <<EOF\nbody\nEOF\nls", "cat \nls", "cat <<EOF\nbody\nEOF\nls"},
		{"cat <<'EOF'\nx\nEOF", "cat ", "cat <<\"\"\nx\nEOF"},
		{"cat <<EOF\nEOF", "cat <<EOF\nEOF", "cat <<EOF\nEOF"}, // no body line: the pattern needs one
		{"a <<-X\n\nX tail", "a  tail", "a <<-X\n\nX tail"},    // empty body line, terminator then \b
		{`echo "a \" b" 'c d' z`, `echo "a \" b" 'c d' z`, `echo "" "" z`},
		{"echo \"a\\\nb\"", "echo \"a\\\nb\"", "echo \"a\\\nb\""}, // backslash before newline: no match
		// The regex backtracks (\w+ gives back "X"), so the shorter word EOF matches the terminator.
		{"cat <<EOFX\nbody\nEOF", "cat ", "cat <<EOFX\nbody\nEOF"},
	}
	for _, c := range cases {
		if got := removeHeredocs(c.in); got != c.heredoc {
			t.Errorf("removeHeredocs(%q) = %q, want %q", c.in, got, c.heredoc)
		}
		if got := replaceQuoted(c.in); got != c.quoted {
			t.Errorf("replaceQuoted(%q) = %q, want %q", c.in, got, c.quoted)
		}
	}
}

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-3 }

func newFile(t *testing.T, tr *testkit.Transcript, partial bool) string {
	t.Helper()
	return tr.Write(filepath.Join(t.TempDir(), "p", "s.jsonl"), partial)
}

func load(t *testing.T, path string, opts Options) *File {
	t.Helper()
	f, err := NewParser(opts).LoadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func kinds(s *Stream) []string {
	var out []string
	for _, e := range s.Events {
		out = append(out, e.Kind.String())
	}
	return out
}

func TestStreamedChunksMergeIntoOneTurn(t *testing.T) {
	tr := testkit.New(1_000_000)
	tr.Human("hi", 0, false, false)
	read := tr.Tool("Read", testkit.Obj{"file_path": "a.py"})
	tr.TurnWith(testkit.TurnOpts{Dur: 6, Ctx: 30_000, Out: 400, Chunks: 3}, read)
	tr.ResultWith(read, testkit.ResultOpts{Gap: 0.5})
	main := load(t, newFile(t, tr, false), DefaultOptions()).Main()
	if got := kinds(main); !reflect.DeepEqual(got, []string{"human", "turn", "result"}) {
		t.Fatalf("kinds = %v", got)
	}
	turn := main.Events[1]
	if turn.Out != 400 || turn.Ctx != 30_000 || !approx(turn.End-turn.Start, 6) || turn.Model != testkit.Model {
		t.Errorf("turn = %+v", turn)
	}
	if len(turn.Tools) != 1 || turn.Tools[0].Name != "Read" {
		t.Errorf("tools = %+v", turn.Tools)
	}
}

func TestSidechainSinceMetaAndPartialLine(t *testing.T) {
	main := testkit.New(1_000_000)
	main.Human("old", 0, false, false) // before Since: dropped
	main.Human("new", 100, false, false)
	main.Human("<meta>", 1, false, true) // isMeta: no human event
	main.Turn()
	side := testkit.NewSide(1_000_050, "abc")
	side.TurnWith(testkit.TurnOpts{Dur: 3})
	main.Lines = append(main.Lines, side.Lines...)
	opts := DefaultOptions()
	opts.Since = 1_000_050
	f := load(t, newFile(t, main, true), opts)
	if len(f.Streams) != 2 || f.Get("main") == nil || f.Get("side:abc") == nil {
		t.Fatalf("streams = %+v", f.Streams)
	}
	if got := kinds(f.Main()); !reflect.DeepEqual(got, []string{"human", "turn"}) {
		t.Errorf("main kinds = %v", got)
	}
	if f.Main().CWD != testkit.CWD {
		t.Errorf("cwd = %q", f.Main().CWD)
	}
	if got := kinds(f.Get("side:abc")); !reflect.DeepEqual(got, []string{"turn"}) {
		t.Errorf("side kinds = %v", got)
	}
}

// The line prefilter must never change what is read: lines of other types, type-first user lines, an escaped
// type name, a type that is cut off and a type longer than the look-ahead all give the same events with it off.
func TestPrefilterGivesTheSameEvents(t *testing.T) {
	tr := testkit.New(1_000_000)
	tr.Human("go", 1, true, false)
	tr.Turn()
	extra := []string{
		`{"type":"api-request","sessionId":"s","id":"x","timestamp":"2001-09-09T01:46:40Z"}`,
		`{"type":"queue-operation","operation":"enqueue"}`,
		`{"type":"file-history-snapshot","messageId":"m","snapshot":{"a":"{\"type\":\"user\"}"}}`,
		`{"type":"user","timestamp":"2001-09-09T01:46:41Z","message":{"role":"user","content":"typed first"}}`,
		`{"type":"user","timestamp":"2001-09-09T01:46:42Z","message":{"role":"user","content":"typed escaped"}}`,
		`{"type":"assistant","timestamp":"2001-09-09T01:46:43Z","requestId":"r1","message":{"id":"m1","content":[]}}`,
		`{"type":"assist`,
		`{"type":"`,
		`{"type":"` + "an-extremely-long-type-name-that-goes-past-the-look-ahead-window" + `","x":1}`,
		`{"type":""}`,
	}
	data := []byte{}
	for _, l := range extra {
		data = append(data, l...)
		data = append(data, '\n')
	}
	data = append(data, tr.Bytes(false)...)
	on := DefaultOptions()
	off := DefaultOptions()
	off.NoPrefilter = true
	a := NewParser(on).Parse(data)
	b := NewParser(off).Parse(data)
	if !reflect.DeepEqual(a, b) {
		t.Errorf("events differ with the prefilter on:\n on=%+v\noff=%+v", a, b)
	}
	if got := len(a.Main().Events); got < 4 {
		t.Errorf("only %d events: the typed lines must survive the prefilter", got)
	}
}

func TestFindTranscriptsFiltersByMtime(t *testing.T) {
	old := ProjectsDir
	ProjectsDir = t.TempDir()
	defer func() { ProjectsDir = old }()
	testkit.New(1).Write(filepath.Join(ProjectsDir, "p", "a.jsonl"), false)
	if n := len(FindTranscripts(0)); n != 1 {
		t.Errorf("found %d, want 1", n)
	}
	if n := len(FindTranscripts(4_000_000_000)); n != 0 {
		t.Errorf("found %d, want 0", n)
	}
}

func TestClassify(t *testing.T) {
	tr := testkit.New(1_000_000)
	tr.Human("fix the bug", 0, true, false)
	tr.Human("older version, no origin field", 5, false, false)
	tr.Human("<command-name>/model</command-name>", 5, false, false)
	tr.Human("[Request interrupted by user]", 5, false, false)
	f := load(t, newFile(t, tr, false), DefaultOptions())
	if got := kinds(f.Main()); !reflect.DeepEqual(got, []string{"human", "human", "human", "human"}) {
		t.Errorf("typed and old-style prompts: %v", got)
	}
	if f.Main().Events[0].Text != "fix the bug" {
		t.Errorf("text = %q", f.Main().Events[0].Text)
	}

	tr = testkit.New(1_000_000)
	agent := tr.Tool("Agent", testkit.Obj{"prompt": "x", "run_in_background": true})
	tr.Notification(agent, 0)
	tr.Compact(1)
	for _, text := range []string{"<local-command-stdout>Set model to Opus</local-command-stdout>",
		"<local-command-caveat>Caveat: ...</local-command-caveat>", "<bash-stdout>ok</bash-stdout>"} {
		tr.Human(text, 1, false, false)
	}
	evs := load(t, newFile(t, tr, false), DefaultOptions()).Main().Events
	for _, e := range evs {
		if e.Kind != KindSystem {
			t.Errorf("want only system events, got %v", kinds(&Stream{Events: evs}))
			break
		}
	}
	if len(evs) != 5 || evs[0].ToolUseID != agent["id"] || evs[1].ToolUseID != "" || !evs[0].Notice || evs[1].Notice {
		t.Errorf("notices: %+v", evs)
	}

	tr = testkit.New(1_000_000)
	tr.Human("<task-notification> <tool-use-id>toolu_9</tool-use-id> </task-notification>", 0, false, false)
	ev := load(t, newFile(t, tr, false), DefaultOptions()).Main().Events[0]
	if ev.Kind != KindSystem || ev.ToolUseID != "toolu_9" {
		t.Errorf("notice marked only by its text: %+v", ev)
	}

	tr = testkit.New(1_000_000)
	tr.Human("<bash-stdout>pasted by the user</bash-stdout>", 0, true, false)
	if got := kinds(load(t, newFile(t, tr, false), DefaultOptions()).Main()); !reflect.DeepEqual(got, []string{"human"}) {
		t.Errorf("origin human wins over text: %v", got)
	}
}

func TestSystemReminderLines(t *testing.T) {
	build := func() *testkit.Transcript {
		tr := testkit.New(1_000_000)
		tr.Human("<system-reminder>\nhook output\n</system-reminder>", 0, false, false)
		tr.HumanBlocks(1, true, "<system-reminder>\nnote\n</system-reminder>", "fix the bug")
		tr.Human("<system-reminder>\nonly this\n</system-reminder>", 1, true, false) // typed origin: stays human
		return tr
	}
	fixed := load(t, newFile(t, build(), false), DefaultOptions()).Main().Events
	if got := kinds(&Stream{Events: fixed}); !reflect.DeepEqual(got, []string{"system", "human", "human"}) {
		t.Errorf("with the fix: %v", got)
	}
	if fixed[1].Text != "fix the bug" {
		t.Errorf("reminder stripped from typed text: %q", fixed[1].Text)
	}
}

func TestRetryTracker(t *testing.T) {
	bash := func(id, cmd string) *Tool { return &Tool{ID: id, Name: "Bash", Command: cmd} }
	other := func(id, name string) *Tool { return &Tool{ID: id, Name: name} }

	t.Run("loop size is calls between failure and rerun", func(t *testing.T) {
		tr := NewRetryTracker()
		if _, ok := tr.OnCall(bash("b1", "python run.py")); ok {
			t.Fatal("first run is no loop")
		}
		tr.OnResult("b1", true, "")
		tr.OnCall(other("e1", "Edit"))
		tr.OnCall(other("e2", "Edit"))
		if n, ok := tr.OnCall(bash("b2", "python run.py")); !ok || n != 2 {
			t.Fatalf("loop = %d, %v", n, ok)
		}
		tr.OnResult("b2", false, "")
		if _, ok := tr.OnCall(bash("b3", "python run.py")); ok {
			t.Fatal("success clears the failure")
		}
	})
	t.Run("rerun with different args, same key", func(t *testing.T) {
		tr := NewRetryTracker()
		tr.OnCall(bash("a", "pytest tests -x"))
		tr.OnResult("a", true, "")
		tr.OnCall(other("e", "Write"))
		if n, ok := tr.OnCall(bash("b", "pytest tests -x -k foo")); !ok || n != 1 {
			t.Fatalf("loop = %d, %v", n, ok)
		}
		tr.OnResult("b", true, "")
		tr.OnCall(other("e2", "Edit"))
		if _, ok := tr.OnCall(bash("c", "pytest tests -k foo")); ok {
			t.Fatal("a different third word is a different command")
		}
	})
	t.Run("retry without an edit is not a fix loop", func(t *testing.T) {
		tr := NewRetryTracker()
		tr.OnCall(bash("a", "npm run build"))
		tr.OnResult("a", true, "")
		if _, ok := tr.OnCall(bash("b", "npm run build")); ok {
			t.Fatal("immediate retry")
		}
		tr.OnResult("b", true, "")
		tr.OnCall(other("r", "Read"))
		tr.OnCall(other("g", "Grep"))
		if _, ok := tr.OnCall(bash("c", "npm run build")); ok {
			t.Fatal("looked around, changed nothing")
		}
		tr.OnResult("c", true, "")
		tr.OnCall(other("e", "Edit"))
		if n, ok := tr.OnCall(bash("d", "npm run build")); !ok || n != 1 {
			t.Fatalf("edited then reran: %d, %v", n, ok)
		}
	})
	t.Run("edit issued in parallel with the failing run is not the fix", func(t *testing.T) {
		tr := NewRetryTracker()
		tr.OnCall(bash("a", "make test"))
		tr.OnCall(other("e", "Edit"))
		tr.OnResult("a", true, "")
		if _, ok := tr.OnCall(bash("b", "make test")); ok {
			t.Fatal("not a fix loop")
		}
	})
	t.Run("piped failure", func(t *testing.T) {
		tr := NewRetryTracker()
		tr.OnCall(bash("a", "python -m unittest 2>&1 | tail -3"))
		tr.OnResult("a", false, "FAILED (failures=1)")
		tr.OnCall(other("e", "Edit"))
		if n, ok := tr.OnCall(bash("b", "python -m unittest 2>&1 | tail -3")); !ok || n != 1 {
			t.Fatalf("loop = %d, %v", n, ok)
		}
	})
}

func TestParseTS(t *testing.T) {
	cases := map[string]float64{
		"2026-12-12T20:17:03.123Z":     1797106623.123,
		"2026-12-12T20:17:03Z":         1797106623,
		"2026-12-12T21:17:03.5+01:00":  1797106623.5,
		"2026-12-12T20:17:03.1234567Z": 1797106623.123456, // digits beyond the sixth are dropped
	}
	for in, want := range cases {
		got, ok := ParseTS([]byte(in))
		if !ok || math.Abs(got-want) > 1e-6 {
			t.Errorf("ParseTS(%q) = %v, %v; want %v", in, got, ok, want)
		}
	}
	if _, ok := ParseTS([]byte("not a time")); ok {
		t.Error("garbage must fail")
	}
}
