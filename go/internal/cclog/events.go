package cclog

import (
	"bytes"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/valyala/fastjson"
)

// Kind is the type of an Event.
type Kind uint8

const (
	KindTurn   Kind = iota + 1 // one model request (streamed chunks merged)
	KindResult                 // tool results
	KindHuman                  // typed by the user
	KindSystem                 // written by Claude Code (task notices, summaries, command output)
)

func (k Kind) String() string {
	switch k {
	case KindTurn:
		return "turn"
	case KindResult:
		return "result"
	case KindHuman:
		return "human"
	case KindSystem:
		return "system"
	}
	return "?"
}

// Tool is one tool_use block of a turn. Only the input fields the estimator reads are kept.
type Tool struct {
	ID           string
	Name         string
	TS           float64
	Command      string // input.command when it is a string (Bash)
	Background   bool   // input.run_in_background is truthy
	AgentName    string // input.name (named agents)
	WrittenLines int    // lines written by an edit tool (see WrittenLines); 0 for other tools
}

// Result is one tool_result block.
type Result struct {
	ID       string
	Error    bool
	Text     string // tail of the text (ResultTextChars characters)
	Prompted bool   // a person answered a permission prompt for this call
	Denied   bool   // the call never ran
	Launched bool   // the call started background work
}

// Event is one entry of a stream. Which fields are set depends on Kind.
type Event struct {
	Kind Kind
	TS   float64 // result, human, system

	// turn
	Req    string
	Start  float64
	End    float64
	Model  string
	Effort string
	Ctx    int64
	Out    int64
	Tools  []Tool

	// result
	Results []Result

	// human
	Text string

	// system
	ToolUseID string // the background tool a notice ends ("" = none)
	Teammate  string
	Notice    bool
}

// Stream is the events of the main conversation or of one subagent.
type Stream struct {
	Name   string // "main" or "side:<agentId>"
	CWD    string
	Events []Event
}

// File is one parsed transcript: its streams in order of first appearance.
type File struct {
	Streams []*Stream
	// MinTS and MaxTS bound the timestamps of every user/assistant line of the file, before the Since/Until
	// window is applied (0 when there is none). A cache uses them to tell whether moving the window changes
	// what this file contributes.
	MinTS, MaxTS float64
}

// Get returns the stream with this name, or nil.
func (f *File) Get(name string) *Stream {
	for _, s := range f.Streams {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// Main returns the main stream (nil when the file has none in the window).
func (f *File) Main() *Stream { return f.Get("main") }

// Options controls how a transcript is read.
type Options struct {
	Since float64 // lines before this timestamp are dropped
	Until float64 // lines after this timestamp are dropped
	// NoPrefilter turns off the cheap look at the start of a line that skips lines of types the parser
	// ignores anyway. The result is the same; it exists so tests can check that.
	NoPrefilter bool
}

// DefaultOptions reads everything.
func DefaultOptions() Options {
	return Options{Since: 0, Until: math.Inf(1)}
}

// truthy reports whether a decoded JSON value is true, a non-zero number, or a non-empty string, array or object.
func truthy(v *fastjson.Value) bool {
	if v == nil {
		return false
	}
	switch v.Type() {
	case fastjson.TypeTrue:
		return true
	case fastjson.TypeNumber:
		f, _ := v.Float64()
		return f != 0
	case fastjson.TypeString:
		b, _ := v.StringBytes()
		return len(b) > 0
	case fastjson.TypeArray:
		a, _ := v.Array()
		return len(a) > 0
	case fastjson.TypeObject:
		o, _ := v.Object()
		return o.Len() > 0
	}
	return false
}

// str returns v as a string when it is one, else "".
func str(v *fastjson.Value) string {
	if v == nil || v.Type() != fastjson.TypeString {
		return ""
	}
	b, _ := v.StringBytes()
	return string(b)
}

func num(v *fastjson.Value) int64 {
	if v == nil || v.Type() != fastjson.TypeNumber {
		return 0
	}
	if i, err := v.Int64(); err == nil {
		return i
	}
	f, _ := v.Float64()
	return int64(f)
}

// tailRunes returns the last n characters (code points) of b.
func tailRunes(b []byte, n int) string {
	if len(b) <= n {
		return string(b)
	}
	cut := len(b)
	for i := 0; i < n && cut > 0; i++ {
		_, size := utf8.DecodeLastRune(b[:cut])
		cut -= size
	}
	return string(b[cut:])
}

// headRunes returns the first n characters (code points) of s.
func headRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	count := 0
	for i := range s {
		if count == n {
			return s[:i]
		}
		count++
	}
	return s
}

// WrittenLines counts the lines an edit tool input writes: content, new_string, new_source and every
// edits[].new_string, each as newlines + 1 when not empty.
func WrittenLines(input *fastjson.Value) int {
	if input == nil || input.Type() != fastjson.TypeObject {
		return 0
	}
	total := 0
	count := func(v *fastjson.Value) {
		if v == nil || v.Type() != fastjson.TypeString {
			return
		}
		b, _ := v.StringBytes()
		if len(b) > 0 {
			total += bytes.Count(b, []byte{'\n'}) + 1
		}
	}
	count(input.Get("content"))
	count(input.Get("new_string"))
	count(input.Get("new_source"))
	if edits := input.Get("edits"); edits != nil && edits.Type() == fastjson.TypeArray {
		items, _ := edits.Array()
		for _, e := range items {
			if e.Type() == fastjson.TypeObject {
				count(e.Get("new_string"))
			}
		}
	}
	return total
}

// IsSystemLine is true for a user-type line that the user did not write. Newer Claude Code versions mark typed
// prompts with origin.kind "human" and notices with "task-notification"; older lines only have text.
func IsSystemLine(obj *fastjson.Value, text string) bool {
	kind := originKind(obj)
	if kind == "human" {
		return false
	}
	if SystemOrigins[kind] || str(obj.Get("promptSource")) == "system" {
		return true
	}
	if t := str(obj.Get("turnOrigin")); t == "task_notification" || t == "peer" {
		return true
	}
	if truthy(obj.Get("isCompactSummary")) {
		return true
	}
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	for _, p := range SystemPrefixes {
		if strings.HasPrefix(trimmed, p) {
			return true
		}
	}
	return false
}

func originKind(obj *fastjson.Value) string {
	origin := obj.Get("origin")
	if origin == nil {
		return ""
	}
	if origin.Type() == fastjson.TypeObject {
		return str(origin.Get("kind"))
	}
	return str(origin)
}

// IsNotice is a system line that reports background work: a task's completion notice or a message from
// another session or teammate (not a compaction summary, skill text or /command output).
func IsNotice(obj *fastjson.Value, text string) bool {
	if SystemOrigins[originKind(obj)] {
		return true
	}
	if t := str(obj.Get("turnOrigin")); t == "task_notification" || t == "peer" {
		return true
	}
	trimmed := strings.TrimLeftFunc(text, unicode.IsSpace)
	if strings.HasPrefix(trimmed, "<task-notification>") || strings.HasPrefix(trimmed, "Another Claude session sent a message") {
		return true
	}
	return teammateID(text) != ""
}

// noticeToolID extracts the id from `<tool-use-id>\s*([^<\s]+)\s*</tool-use-id>`.
func noticeToolID(text string) string {
	const open, close = "<tool-use-id>", "</tool-use-id>"
	from := 0
	for {
		i := strings.Index(text[from:], open)
		if i < 0 {
			return ""
		}
		p := from + i + len(open)
		for p < len(text) {
			r, size := utf8.DecodeRuneInString(text[p:])
			if !unicode.IsSpace(r) {
				break
			}
			p += size
		}
		q := p
		for q < len(text) {
			r, size := utf8.DecodeRuneInString(text[q:])
			if r == '<' || unicode.IsSpace(r) {
				break
			}
			q += size
		}
		if q > p {
			r := q
			for r < len(text) {
				c, size := utf8.DecodeRuneInString(text[r:])
				if !unicode.IsSpace(c) {
					break
				}
				r += size
			}
			if strings.HasPrefix(text[r:], close) {
				return text[p:q]
			}
		}
		from = from + i + 1
	}
}

// teammateID extracts the id from `<teammate-message[^>]*\bteammate_id="([^"]+)"`.
func teammateID(text string) string {
	const open = "<teammate-message"
	from := 0
	for {
		i := strings.Index(text[from:], open)
		if i < 0 {
			return ""
		}
		start := from + i + len(open)
		end := strings.IndexByte(text[start:], '>')
		tag := text[start:]
		if end >= 0 {
			tag = text[start : start+end]
		}
		const key = `teammate_id="`
		k := 0
		for {
			j := strings.Index(tag[k:], key)
			if j < 0 {
				break
			}
			pos := k + j
			// \b before "teammate_id": the previous character is not a word character. At pos 0 the previous
			// character is the "e" of "<teammate-message", a word character, so there is no boundary.
			if pos > 0 && !isWordRune(rune(tag[pos-1])) {
				rest := tag[pos+len(key):]
				if q := strings.IndexByte(rest, '"'); q > 0 {
					return rest[:q]
				}
			}
			k = pos + 1
		}
		from = from + i + 1
	}
}

// PermissionFlags gives (prompted, denied) of a tool_result line: a person answered a permission prompt / the call never ran.
func PermissionFlags(obj *fastjson.Value) (prompted, denied bool) {
	decision := obj.Get("permissionDecision")
	denialKind := truthy(obj.Get("toolDenialKind"))
	if decision == nil || decision.Type() != fastjson.TypeObject {
		return false, denialKind
	}
	prompted = PromptedSources[str(decision.Get("source"))] || decision.Exists("grantScope")
	return prompted, str(decision.Get("decision")) == "reject" || denialKind
}

// isLaunchLine is true when a tool_result line says its call started background work (structured field or launch text).
func isLaunchLine(obj *fastjson.Value, text []byte) bool {
	if tur := obj.Get("toolUseResult"); tur != nil && tur.Type() == fastjson.TypeObject {
		if truthy(tur.Get("backgroundTaskId")) || truthy(tur.Get("isAsync")) {
			return true
		}
	}
	trimmed := bytes.TrimLeftFunc(text, unicode.IsSpace)
	for _, p := range launchResultPrefixes {
		if len(trimmed) >= len(p) && strings.EqualFold(string(trimmed[:len(p)]), p) {
			return true
		}
	}
	return false
}

// BackgroundIDs are the tool calls that started background work: run_in_background, or a result saying it was launched.
func BackgroundIDs(events []Event) map[string]bool {
	ids := map[string]bool{}
	for i := range events {
		ev := &events[i]
		switch ev.Kind {
		case KindTurn:
			for _, t := range ev.Tools {
				if t.Background {
					ids[t.ID] = true
				}
			}
		case KindResult:
			for _, r := range ev.Results {
				if r.Launched {
					ids[r.ID] = true
				}
			}
		}
	}
	return ids
}

// IsInstant is a call that returns at once (Read, Edit, task list, messages, a read-only shell command): when it
// took QuickToolMaxSeconds or more, it waited.
func IsInstant(t *Tool) bool {
	return InstantTools[t.Name] || (t.Name == "Bash" && IsQuickCommand(t.Command))
}
