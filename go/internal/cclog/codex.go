package cclog

import (
	"bytes"
	"regexp"
	"strings"

	"github.com/valyala/fastjson"
)

// A Codex task spans many model requests. response_item carries the calls and
// results, event_msg carries lifecycle events and sometimes duplicates them.
// Keep an index into Events since usage can arrive AFTER a tool's output.
type rollout struct {
	stream   Stream
	settings TurnSettings
	start    float64
	last     int
	closed   bool
	human    bool
	total    int64
	usageID  string
}

func (ps *Parser) parseCodex(data []byte) *File {
	f := &File{}
	r := rollout{stream: Stream{Name: "main"}, last: -1}
	for line := range bytes.Lines(data) {
		v, err := ps.p.ParseBytes(line)
		if err != nil {
			continue
		}
		ts, ok := ParseTS(v.GetStringBytes("timestamp"))
		if !ok {
			continue
		}
		if f.MinTS == 0 || ts < f.MinTS {
			f.MinTS = ts
		}
		f.MaxTS = max(f.MaxTS, ts)
		p := v.Get("payload")
		if p == nil {
			continue
		}
		kind := str(v.Get("type"))
		switch kind {
		case "session_meta":
			r.stream.CWD = str(p.Get("cwd"))
			if p.Get("source", "subagent") != nil || str(p.Get("source")) == "subagent" {
				r.stream.Name = "side:" + str(p.Get("id"))
			}
		case "turn_context":
			if r.stream.CWD == "" {
				r.stream.CWD = str(p.Get("cwd"))
			}
			r.settings.Model = str(p.Get("model"))
			r.settings.Effort = str(p.Get("effort"))
			if r.start == 0 {
				r.start = ts
			}
		case "event_msg":
			r.event(p, ts)
		case "response_item":
			r.response(p, ts)
		case "token_usage_record":
			if id := str(p.Get("response_id")); id != "" && id == r.usageID {
				continue
			}
			r.usageID = str(p.Get("response_id"))
			r.usage(p.Get("usage"), str(p.Get("model")), r.usageID)
		case "compacted":
			r.reset(ts)
		}
	}
	// Keep context and tool boundaries outside the window for reconstruction,
	// then clip the first request so pre-window work is never charged.
	events := r.stream.Events[:0]
	for _, e := range r.stream.Events {
		ts := e.TS
		if e.Kind == KindTurn {
			ts = e.End
			e.Start = max(e.Start, ps.opts.Since)
		}
		if ts >= ps.opts.Since && ts <= ps.opts.Until {
			events = append(events, e)
		}
	}
	if len(events) > 0 {
		r.stream.Events = events
		f.Streams = []*Stream{&r.stream}
	}
	return f
}

func (r *rollout) reset(ts float64) {
	r.start = ts
	r.last = -1
	r.closed = false
	r.human = false
}

func (r *rollout) usage(u *fastjson.Value, model, id string) {
	if r.last < 0 || u == nil {
		return
	}
	t := &r.stream.Events[r.last]
	if id != "" {
		t.Req = id
	}
	if model != "" {
		t.Model = model
	}
	// Both cached input and reasoning output are already included.
	t.Ctx = num(u.Get("input_tokens"))
	t.Out = num(u.Get("output_tokens"))
	r.closed = true
	r.start = max(r.start, t.End)
}

func (r *rollout) event(p *fastjson.Value, ts float64) {
	var text string
	switch str(p.Get("type")) {
	case "task_started", "turn_started":
		r.reset(ts)
		return
	case "task_complete", "turn_complete", "turn_aborted":
		r.reset(0)
		return
	case "token_count":
		info := p.Get("info")
		total := num(info.Get("total_token_usage", "total_tokens"))
		if r.last >= 0 && r.stream.Events[r.last].Req == "" && (total == 0 || total != r.total) {
			r.usage(info.Get("last_token_usage"), "", "")
		}
		if total != 0 {
			r.total = total
		}
		return
	case "user_message":
		text = str(p.Get("message"))
	case "item_completed":
		item := p.Get("item")
		switch str(item.Get("type")) {
		case "UserMessage", "user_message":
			text = messageText(item.Get("content"))
		case "CommandExecution", "command_execution":
			// Desktop may wrap a shell command in an opaque custom exec call.
			if r.last < 0 {
				return
			}
			tools := r.stream.Events[r.last].Tools
			if len(tools) == 1 && tools[0].Name == "exec" {
				if cmd := commandText(item.Get("command")); cmd != "" {
					tools[0].Name = "Bash"
					tools[0].Command = cmd
				}
			}
			return
		default:
			return
		}
	default:
		return
	}
	// A steering message within a running task isn't a new request. Ignore
	// role=user response items (also used for injected instructions).
	if r.human {
		return
	}
	r.human = true
	r.start = ts
	r.stream.Events = append(r.stream.Events, Event{Kind: KindHuman, TS: ts, Text: headRunes(text, HumanTextChars)})
}

func (r *rollout) response(p *fastjson.Value, ts float64) {
	kind := str(p.Get("type"))
	var tool Tool
	switch kind {
	case "message":
		if str(p.Get("role")) != "assistant" {
			return
		}
	case "function_call", "custom_tool_call", "local_shell_call", "web_search_call":
		tool = codexTool(p, kind, ts)
	case "function_call_output", "custom_tool_call_output":
		output := p.Get("output")
		text := str(output)
		if output != nil && output.Type() == fastjson.TypeArray {
			var parts []string
			for _, block := range output.GetArray() {
				parts = append(parts, str(block.Get("text")))
			}
			text = strings.Join(parts, "\n")
		}
		result := Result{ID: str(p.Get("call_id")), Text: tailRunes([]byte(text), ResultTextChars), Error: failedExit.MatchString(text)}
		r.stream.Events = append(r.stream.Events, Event{Kind: KindResult, TS: ts, Results: []Result{result}})
		r.closed = true
		r.start = ts
		return
	default:
		return
	}
	if r.last < 0 || r.closed {
		if r.start == 0 {
			r.start = ts
		}
		r.last = len(r.stream.Events)
		r.stream.Events = append(r.stream.Events, Event{Kind: KindTurn, Start: min(r.start, ts), Model: r.settings.Model, Effort: r.settings.Effort})
		r.closed = false
	}
	t := &r.stream.Events[r.last]
	t.End = ts
	if tool.Name != "" {
		t.Tools = append(t.Tools, tool)
	}
}

var failedExit = regexp.MustCompile(`(?im)^(?:process exited with code|exit code:)\s*-?[1-9]\d*\b`)

func commandText(v *fastjson.Value) string {
	if v == nil || v.Type() != fastjson.TypeArray {
		return str(v)
	}
	var words []string
	for _, a := range v.GetArray() {
		words = append(words, str(a))
	}
	if n := len(words); n >= 3 {
		switch strings.ToLower(words[n-2]) {
		case "-c", "-lc", "-command":
			return words[n-1]
		}
	}
	return strings.Join(words, " ")
}

func codexTool(p *fastjson.Value, kind string, ts float64) Tool {
	t := Tool{ID: str(p.Get("call_id")), Name: str(p.Get("name")), TS: ts}
	if t.ID == "" {
		t.ID = str(p.Get("id"))
	}
	if kind == "web_search_call" {
		t.Name = "WebSearch"
	}
	if kind == "local_shell_call" {
		t.Name = "Bash"
		t.Command = commandText(p.Get("action", "command"))
	}
	var args fastjson.Parser
	a, _ := args.Parse(str(p.Get("arguments")))
	switch t.Name {
	case "exec_command", "shell_command", "shell":
		t.Name = "Bash"
		t.Command = str(a.Get("cmd"))
		if t.Command == "" {
			t.Command = commandText(a.Get("command"))
		}
	case "apply_patch":
		t.Name = "Edit"
		patch := str(p.Get("input"))
		if patch == "" {
			patch = str(a.Get("patch"))
		}
		for line := range strings.SplitSeq(patch, "\n") {
			if strings.HasPrefix(line, "+") {
				t.WrittenLines++
			}
		}
	case "update_plan":
		t.Name = "TodoWrite"
	case "request_user_input":
		t.Name = "AskUserQuestion"
	case "spawn_agent":
		t.Name = "Agent"
		t.Background = true
	case "read_file", "view_image":
		t.Name = "Read"
	case "list_dir", "grep_files":
		t.Name = "Grep"
	}
	return t
}
