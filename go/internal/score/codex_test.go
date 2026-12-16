package score

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-howlong/internal/cclog"
	"claude-howlong/internal/estimate"
	"claude-howlong/internal/rates"
)

// Exercise the same data path as sync -> estimate -> Stop, including a
// JSONL file that is still growing and an unrelated session in the project.
func TestCodexLifecycle(t *testing.T) {
	e := setup(t)
	old := cclog.Codex
	cclog.Codex = true
	t.Cleanup(func() { cclog.Codex = old })
	t.Setenv("CODEX_THREAD_ID", "active")
	e.session = filepath.Join(cclog.ProjectsDir, "2026", "02", "17", "rollout-date-active.jsonl")
	if err := os.MkdirAll(filepath.Dir(e.session), 0755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	line := func(sec int, kind, payload string) {
		fmt.Fprintf(&b, `{"timestamp":%q,"type":%q,"payload":%s}`+"\n", base.Add(time.Duration(sec)*time.Second).Format(time.RFC3339), kind, payload)
	}
	write := func() {
		if err := os.WriteFile(e.session, []byte(b.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
	start := func(s int) {
		line(s, "event_msg", `{"type":"task_started"}`)
		line(s, "turn_context", `{"cwd":"C:/work/demo","model":"gpt-test","effort":"high"}`)
		line(s, "event_msg", `{"type":"item_completed","item":{"type":"UserMessage","content":[{"type":"text","text":"go"}]}}`)
	}
	line(0, "session_meta", `{"id":"active","cwd":"C:/work/demo","source":"cli"}`)
	start(0)
	for i := 0; i < 30; i++ {
		s := 5 * i
		line(s+4, "response_item", fmt.Sprintf(`{"type":"function_call","name":"exec_command","call_id":"c%d","arguments":"{\"cmd\":\"go test ./...\"}"}`, i))
		line(s+4, "token_usage_record", fmt.Sprintf(`{"model":"gpt-test","response_id":"resp%d","usage":{"input_tokens":%d,"output_tokens":80}}`, i, 1000+100*i))
		line(s+5, "response_item", fmt.Sprintf(`{"type":"function_call_output","call_id":"c%d","output":"ok"}`, i))
	}
	write()
	res, err := rates.Measure(rates.Options{Parser: cclog.DefaultOptions()})
	if err != nil {
		t.Fatal(err)
	}
	if m := res.Rates.Models["gpt-test"]; m == nil || m.Turns != 30 {
		t.Fatalf("calibration: %+v", m)
	}
	data, err := json.Marshal(res.Rates)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(e.data("rates.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(filepath.Dir(e.session), "rollout-other.jsonl")
	if err = os.WriteFile(other, []byte(strings.ReplaceAll(b.String(), "gpt-test", "other")), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := estimate.Run([]byte(`{"project":"C:/work/demo","task":"change","scenarios":[{"name":"expected","weight":1,"edits":1,"write_lines":2}]}`), base.Add(151*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	rec := result.Record
	if rec.Model != "gpt-test" || rec.Effort != "high" || rec.Counts["start_context_tokens"] != float64(3900) {
		t.Fatalf("settings: %+v", rec)
	}
	line(152, "response_item", fmt.Sprintf(`{"type":"message","role":"assistant","content":[{"type":"output_text","text":%q}]}`, rec.ID))
	line(152, "event_msg", `{"type":"task_complete"}`)
	write()
	hook := `{"transcript_path":` + jsonString(e.session) + `}`
	runHook(e, hook)
	if len(e.actuals()) != 0 {
		t.Fatal("scored before approval")
	}
	start(600)
	line(607, "response_item", `{"type":"custom_tool_call","call_id":"patch","name":"apply_patch","input":"*** Begin Patch\n*** Add File: x\n+a\n+b\n*** End Patch"}`)
	line(608, "response_item", `{"type":"custom_tool_call_output","call_id":"patch","output":"ok"}`)
	line(612, "response_item", `{"type":"message","role":"assistant"}`)
	line(612, "event_msg", `{"type":"task_complete"}`)
	write()
	runHook(e, hook)
	if row := e.actuals()[rec.ID]; row.Status != "open" {
		t.Fatalf("open: %+v", row)
	}
	start(800)
	write()
	runHook(e, hook)
	runHook(e, hook)
	rows := e.actuals()
	if row := rows[rec.ID]; len(rows) != 1 || row.Status != "final" || row.Actual["edits"] != 1 || row.Actual["write_lines"] != 2 {
		t.Fatalf("final: %+v", row)
	}
}
