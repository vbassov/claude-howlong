// Package testkit builds synthetic Claude Code transcripts for tests.
package testkit

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Model and CWD are the defaults of the synthetic transcripts.
const (
	Model = "claude-test-1"
	CWD   = `C:\Work\demo`
)

// Obj is a JSON object.
type Obj = map[string]any

// Transcript builds transcript lines in the shape cclog parses.
type Transcript struct {
	T     float64 // time of the last line, Unix seconds
	CWD   string
	Lines []Obj
	extra Obj
	n     int
}

// New starts a main-conversation transcript at start (Unix seconds).
func New(start float64) *Transcript {
	return &Transcript{T: start, CWD: CWD, extra: Obj{"isSidechain": false}}
}

// NewSide starts a subagent (sidechain) transcript.
func NewSide(start float64, agentID string) *Transcript {
	return &Transcript{T: start, CWD: CWD, extra: Obj{"isSidechain": true, "agentId": agentID}}
}

// ISO formats a Unix time the way Claude Code writes timestamps.
func ISO(ts float64) string {
	sec := int64(ts)
	micro := int64((ts-float64(sec))*1e6 + 0.5)
	return time.Unix(sec, micro*1000).UTC().Format("2006-01-02T15:04:05.000000Z")
}

func (t *Transcript) add(o Obj, gap float64) float64 {
	t.T += gap
	for k, v := range t.extra {
		o[k] = v
	}
	o["timestamp"] = ISO(t.T)
	o["cwd"] = t.CWD
	t.Lines = append(t.Lines, o)
	return t.T
}

// Human adds a user message. Typed adds the origin fields newer Claude Code versions write; Meta marks isMeta.
func (t *Transcript) Human(text string, gap float64, typed, meta bool) float64 {
	o := Obj{"type": "user", "message": Obj{"role": "user", "content": text}}
	if meta {
		o["isMeta"] = true
	}
	if typed {
		o["origin"] = Obj{"kind": "human"}
		o["promptSource"] = "typed"
	}
	return t.add(o, gap)
}

// HumanBlocks adds a user message whose content is a list of text blocks.
func (t *Transcript) HumanBlocks(gap float64, typed bool, texts ...string) float64 {
	var blocks []Obj
	for _, s := range texts {
		blocks = append(blocks, Obj{"type": "text", "text": s})
	}
	o := Obj{"type": "user", "message": Obj{"role": "user", "content": blocks}}
	if typed {
		o["origin"] = Obj{"kind": "human"}
		o["promptSource"] = "typed"
	}
	return t.add(o, gap)
}

// Notification adds Claude Code's notice that a background task finished (tool may be nil).
func (t *Transcript) Notification(tool Obj, gap float64) float64 {
	id := ""
	if tool != nil {
		id = fmt.Sprintf("<tool-use-id>%s</tool-use-id> ", tool["id"])
	}
	text := fmt.Sprintf("<task-notification> <task-id>t1</task-id> %s<status>completed</status> </task-notification>", id)
	return t.add(Obj{"type": "user", "origin": Obj{"kind": "task-notification"}, "promptSource": "system",
		"message": Obj{"role": "user", "content": text}}, gap)
}

// PeerMessage adds a message from another Claude session. Claude Code flags these lines isMeta.
func (t *Transcript) PeerMessage(gap float64) float64 {
	return t.add(Obj{"type": "user", "isMeta": true, "message": Obj{"role": "user",
		"content": "Another Claude session sent a message: <cross-session-message from=\"x\">hello</cross-session-message>"}}, gap)
}

// Compact adds the summary line Claude Code writes when it compacts a long conversation.
func (t *Transcript) Compact(gap float64) float64 {
	return t.add(Obj{"type": "user", "isCompactSummary": true, "message": Obj{
		"role": "user", "content": "This session is being continued from a previous conversation..."}}, gap)
}

// Tool builds a tool_use block.
func (t *Transcript) Tool(name string, input Obj) Obj {
	t.n++
	if input == nil {
		input = Obj{}
	}
	return Obj{"type": "tool_use", "id": fmt.Sprintf("tu%d", t.n), "name": name, "input": input}
}

// TurnOpts are the knobs of Turn; zero values mean the default (Dur 5, Ctx 10000, Out 200, Chunks 1).
type TurnOpts struct {
	Dur    float64
	Ctx    int64
	Out    int64
	Model  string
	Chunks int
	Req    string
	Effort string
}

// Turn adds one model request with the default options.
func (t *Transcript) Turn(tools ...Obj) float64 { return t.TurnWith(TurnOpts{}, tools...) }

// TurnWith adds one model request; Chunks > 1 writes it as several streamed lines with the same requestId.
func (t *Transcript) TurnWith(o TurnOpts, tools ...Obj) float64 {
	if o.Dur == 0 {
		o.Dur = 5
	}
	if o.Ctx == 0 {
		o.Ctx = 10_000
	}
	if o.Out == 0 {
		o.Out = 200
	}
	if o.Model == "" {
		o.Model = Model
	}
	if o.Chunks == 0 {
		o.Chunks = 1
	}
	t.n++
	req := o.Req
	if req == "" {
		req = fmt.Sprintf("req%d", t.n)
	}
	for i := 0; i < o.Chunks; i++ {
		last := i == o.Chunks-1
		out := int64(1)
		if last {
			out = o.Out
		}
		usage := Obj{"input_tokens": 10, "cache_read_input_tokens": o.Ctx - 10, "output_tokens": out}
		var content []any
		if last {
			for _, tool := range tools {
				content = append(content, tool)
			}
		} else {
			content = []any{Obj{"type": "text", "text": "..."}}
		}
		line := Obj{"type": "assistant", "requestId": req, "message": Obj{"model": o.Model, "usage": usage, "content": content}}
		if o.Effort != "" {
			line["effort"] = o.Effort
		}
		t.add(line, o.Dur/float64(o.Chunks))
	}
	return t.T
}

// ResultOpts are the knobs of Result; Gap 0 means 1 s and empty Text means "ok".
type ResultOpts struct {
	Gap   float64
	Error bool
	Text  string
	Line  Obj // extra top-level fields of the line (permissionDecision...)
}

// Result adds a tool result one second after the previous line.
func (t *Transcript) Result(tool Obj) float64 { return t.ResultWith(tool, ResultOpts{}) }

// ResultWith adds a tool result.
func (t *Transcript) ResultWith(tool Obj, o ResultOpts) float64 {
	if o.Gap == 0 {
		o.Gap = 1
	}
	if o.Text == "" {
		o.Text = "ok"
	}
	block := Obj{"type": "tool_result", "tool_use_id": tool["id"], "is_error": o.Error, "content": o.Text}
	line := Obj{"type": "user", "message": Obj{"role": "user", "content": []Obj{block}}}
	for k, v := range o.Line {
		line[k] = v
	}
	return t.add(line, o.Gap)
}

// Bytes is the transcript as .jsonl text, with an optional partial last line.
func (t *Transcript) Bytes(partialTail bool) []byte {
	var b strings.Builder
	for _, l := range t.Lines {
		enc, _ := json.Marshal(l)
		b.Write(enc)
		b.WriteByte('\n')
	}
	if partialTail {
		b.WriteString(`{"type": "assistant", "timest`)
	}
	return []byte(b.String())
}

// Write saves the transcript, creating folders.
func (t *Transcript) Write(path string, partialTail bool) string {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		panic(err)
	}
	if err := os.WriteFile(path, t.Bytes(partialTail), 0o644); err != nil {
		panic(err)
	}
	return path
}
