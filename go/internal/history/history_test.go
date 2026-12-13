package history

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/store"
	"claude-howlong/internal/testkit"
)

type obj = testkit.Obj

// session writes one transcript with two typed requests: 3 reads and 1 edit, then 2 reads.
func session(t *testing.T, cwd, name string, base float64) {
	t.Helper()
	tr := testkit.New(base)
	tr.CWD = cwd
	tr.Human("fix the <command-name>parser</command-name> bug", 1, true, false)
	for range 3 {
		read := tr.Tool("Read", obj{"file_path": "a.py"})
		tr.TurnWith(testkit.TurnOpts{Dur: 10}, read)
		tr.Result(read)
	}
	edit := tr.Tool("Edit", obj{"new_string": "x\ny"})
	tr.TurnWith(testkit.TurnOpts{Dur: 10}, edit)
	tr.Result(edit)
	tr.Human("now add the docs", 5, true, false)
	for range 2 {
		read := tr.Tool("Read", obj{"file_path": "b.py"})
		tr.TurnWith(testkit.TurnOpts{Dur: 10}, read)
		tr.Result(read)
	}
	tr.Write(filepath.Join(cclog.ProjectsDir, name, "s.jsonl"), false)
}

func setup(t *testing.T) float64 {
	t.Helper()
	dir := t.TempDir()
	oldP, oldD := cclog.ProjectsDir, cclog.DataDir
	cclog.ProjectsDir, cclog.DataDir = filepath.Join(dir, "projects"), filepath.Join(dir, "data")
	t.Cleanup(func() { store.Reset(); cclog.ProjectsDir, cclog.DataDir = oldP, oldD })
	return float64(time.Now().UnixNano())/1e9 - 3600
}

func TestRequestTextRemovesTagsAndWhitespace(t *testing.T) {
	if got := RequestText("fix <b>the</b>\n  bug"); got != "fix the bug" {
		t.Errorf("%q", got)
	}
}

func TestPastRequestsNewestFirstWithRealCounts(t *testing.T) {
	base := setup(t)
	session(t, `C:\Work\demo`, "C--Work-demo", base)
	rows := Past(Options{Project: "c:/work/demo"})
	if len(rows) != 2 {
		t.Fatalf("%d rows", len(rows))
	}
	if rows[0].Text != "now add the docs" || rows[0].Reads != 2 || rows[1].Text != "fix the parser bug" || rows[1].Reads != 3 || rows[1].Edits != 1 {
		t.Errorf("%+v", rows)
	}
	if rows[1].WriteLines != 2 || rows[1].Minutes <= 0.6 {
		t.Errorf("lines %d minutes %.2f", rows[1].WriteLines, rows[1].Minutes)
	}
}

func TestFiltersByProjectAndWords(t *testing.T) {
	base := setup(t)
	session(t, `C:\Work\demo`, "C--Work-demo", base)
	session(t, `D:\elsewhere`, "D--elsewhere", base)
	if got := len(Past(Options{Project: "c:/work/demo"})); got != 2 {
		t.Errorf("one project: %d", got)
	}
	if got := len(Past(Options{})); got != 4 {
		t.Errorf("everywhere: %d", got)
	}
	if got := len(Past(Options{Words: []string{"DOCS"}})); got != 2 {
		t.Errorf("words are case-insensitive: %d", got)
	}
	if got := len(Past(Options{Words: []string{"docs", "parser"}})); got != 0 {
		t.Errorf("all words must match: %d", got)
	}
}

func TestIndexParsesOnlyNewAndChangedFiles(t *testing.T) {
	base := setup(t)
	session(t, `C:\Work\demo`, "C--Work-demo", base)
	o := Options{Project: "c:/work/demo"}
	first, st := PastStats(o)
	if st.Parsed != 1 || st.FromIndex != 0 {
		t.Errorf("first call: %+v", st)
	}
	again, st := PastStats(o)
	if st.Parsed != 0 || st.FromIndex != 1 || len(again) != len(first) || again[0] != first[0] {
		t.Errorf("second call: %+v", st)
	}
	session(t, `C:\Work\demo`, "C--Work-demo", base+7200) // the same file, rewritten: it changed
	third, st := PastStats(o)
	if st.Parsed != 1 || len(third) != 2 || third[0].Start == first[0].Start {
		t.Errorf("after a change: %+v, %d rows", st, len(third))
	}
	session(t, `D:\elsewhere`, "D--elsewhere", base)
	_, st = PastStats(o)
	if st.Parsed != 1 || st.FromIndex != 1 {
		t.Errorf("a new file: %+v", st)
	}
	noIndex, st := PastStats(Options{Project: "c:/work/demo", NoIndex: true})
	if st.Parsed != 2 || len(noIndex) != 2 {
		t.Errorf("no index: %+v", st)
	}
}

func TestPrintTable(t *testing.T) {
	base := setup(t)
	session(t, `D:\elsewhere`, "D--elsewhere", base)
	o := Options{}
	var out bytes.Buffer
	Print(&out, Past(o), o, 15)
	text := out.String()
	for _, want := range []string{"2 past requests in all projects: median", "(real active time, human waits excluded). Newest first:",
		"when", "[elsewhere] now add the docs"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing %q in\n%s", want, text)
		}
	}
	out.Reset()
	Print(&out, nil, Options{Project: "c:/none", Words: []string{"x"}}, 15)
	if !strings.Contains(out.String(), "No past requests in c:/none (last 60 days) matching [x]") {
		t.Error(out.String())
	}
}
