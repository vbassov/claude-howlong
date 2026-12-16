package cclog

import (
	"fmt"
	"strings"
	"testing"
)

func rolloutLine(sec int, kind, payload string) string {
	return fmt.Sprintf(`{"timestamp":"2025-01-01T00:00:%02dZ","type":%q,"payload":%s}`+"\n", sec, kind, payload)
}

func TestCodexParallelCallsAndDelayedUsage(t *testing.T) {
	data := rolloutLine(0, "session_meta", `{"cwd":"/project","source":"cli"}`) +
		rolloutLine(0, "turn_context", `{"model":"gpt-x","effort":"low"}`) +
		rolloutLine(0, "response_item", `{"type":"message","role":"user","content":[{"type":"input_text","text":"instructions"}]}`) +
		rolloutLine(1, "event_msg", `{"type":"user_message","message":"real request"}`) +
		rolloutLine(1, "event_msg", `{"type":"item_completed","item":{"type":"UserMessage"}}`) +
		rolloutLine(2, "response_item", `{"type":"message","role":"assistant"}`) +
		rolloutLine(3, "response_item", `{"type":"function_call","call_id":"a","name":"shell","arguments":"{\"command\":[\"bash\",\"-lc\",\"go test\"]}"}`) +
		rolloutLine(4, "response_item", `{"type":"function_call","call_id":"b","name":"update_plan","arguments":"invalid"}`) +
		rolloutLine(5, "response_item", `{"type":"function_call_output","call_id":"b","output":"ok"}`) +
		rolloutLine(8, "response_item", `{"type":"function_call_output","call_id":"a","output":[{"type":"input_text","text":"Process exited with code 1"}]}`) +
		rolloutLine(8, "event_msg", `{"type":"token_count","info":{"total_token_usage":{"total_tokens":900},"last_token_usage":{"input_tokens":800,"cached_input_tokens":500,"output_tokens":100,"reasoning_output_tokens":30}}}`) +
		rolloutLine(12, "response_item", `{"type":"message","role":"assistant"}`) +
		rolloutLine(12, "event_msg", `{"type":"token_count","info":{"total_token_usage":{"total_tokens":900},"last_token_usage":{"output_tokens":100}}}`) +
		rolloutLine(12, "token_usage_record", `{"response_id":"r","usage":{"input_tokens":900,"output_tokens":40}}`) +
		rolloutLine(12, "event_msg", `{"type":"token_count","info":{"last_token_usage":{"output_tokens":42}}}`) +
		`{"timestamp":`
	ps := NewParser(DefaultOptions())
	f := ps.parseCodex([]byte(data))
	s := f.Main()
	if s == nil || s.CWD != "/project" || len(s.Events) != 5 {
		t.Fatalf("stream %+v", s)
	}
	e := s.Events
	a, b := e[1], e[4]
	if e[0].Text != "real request" || a.End-a.Start != 3 || a.Out != 100 || a.Ctx != 800 || len(a.Tools) != 2 || a.Tools[0].Command != "go test" || a.Tools[1].Name != "TodoWrite" {
		t.Fatalf("first %+v", e)
	}
	if e[3].Results[0].ID != "a" || !e[3].Results[0].Error || b.End-b.Start != 4 || b.Out != 40 || b.Req != "r" {
		t.Fatalf("second %+v", e)
	}
	ps.opts.Since = f.MinTS + 10
	clipped := ps.parseCodex([]byte(data)).Main().Events
	if len(clipped) != 1 || clipped[0].Model != "gpt-x" || clipped[0].End-clipped[0].Start != 2 {
		t.Fatal(clipped)
	}
	side := ps.parseCodex([]byte(strings.Replace(data, `"cli"`, `{"subagent":{"thread_spawn":{}}}`, 1)))
	if side.Main() != nil || len(side.Streams) != 1 {
		t.Fatal("subagent treated as main")
	}
}

func TestCodexDesktopAndAbort(t *testing.T) {
	data := rolloutLine(1, "event_msg", `{"type":"task_started"}`) +
		rolloutLine(2, "response_item", `{"type":"custom_tool_call","name":"exec","call_id":"x"}`) +
		rolloutLine(2, "token_usage_record", `{"response_id":"one","model":"gpt-x","usage":{"input_tokens":200,"output_tokens":30}}`) +
		rolloutLine(3, "event_msg", `{"type":"item_completed","item":{"type":"CommandExecution","command":["pwsh","-Command","go vet"]}}`) +
		rolloutLine(3, "response_item", `{"type":"custom_tool_call_output","call_id":"x","output":[]}`) +
		rolloutLine(4, "event_msg", `{"type":"turn_aborted"}`) +
		rolloutLine(50, "event_msg", `{"type":"turn_started"}`) +
		rolloutLine(52, "response_item", `{"type":"message","role":"assistant"}`)
	e := NewParser(DefaultOptions()).parseCodex([]byte(data)).Main().Events
	if len(e) != 3 || e[0].Tools[0].Command != "go vet" || e[0].Model != "gpt-x" || e[2].End-e[2].Start != 2 {
		t.Fatal(e)
	}
}
