package cclog

import (
	"bytes"
	"math"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/valyala/fastjson"
)

// ParseTS converts an ISO-8601 timestamp ("2026-12-12T20:17:03.123Z", offsets "+01:00", or no zone = local time)
// into Unix seconds. The fast path covers what Claude Code writes; anything else goes through time.Parse.
func ParseTS(b []byte) (float64, bool) {
	if us, ok := parseISOFast(b); ok {
		return float64(us) / 1e6, true
	}
	s := string(b)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999", "2006-01-02T15:04:05Z07:00", "2006-01-02"} {
		loc := time.UTC
		if !strings.ContainsAny(layout, "Z") || !strings.HasSuffix(layout, "Z07:00") {
			loc = time.Local
		}
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return float64(t.UnixMicro()) / 1e6, true
		}
	}
	return 0, false
}

func digits(b []byte, n int) (int, bool) {
	if len(b) < n {
		return 0, false
	}
	v := 0
	for i := 0; i < n; i++ {
		c := b[i]
		if c < '0' || c > '9' {
			return 0, false
		}
		v = v*10 + int(c-'0')
	}
	return v, true
}

// daysFromCivil is days since 1970-01-01 of a proleptic Gregorian date.
func daysFromCivil(y, m, d int) int64 {
	if m <= 2 {
		y--
	}
	era := y / 400
	if y < 0 {
		era = (y - 399) / 400
	}
	yoe := y - era*400
	mp := (m + 9) % 12
	doy := (153*mp+2)/5 + d - 1
	doe := yoe*365 + yoe/4 - yoe/100 + doy
	return int64(era)*146097 + int64(doe) - 719468
}

// parseISOFast reads YYYY-MM-DDTHH:MM:SS[.f+](Z|±HH:MM) into microseconds since the epoch. Digits beyond the
// sixth of the fraction are dropped.
func parseISOFast(b []byte) (int64, bool) {
	if len(b) < 20 || b[4] != '-' || b[7] != '-' || (b[10] != 'T' && b[10] != ' ') || b[13] != ':' || b[16] != ':' {
		return 0, false
	}
	y, ok1 := digits(b[0:], 4)
	mo, ok2 := digits(b[5:], 2)
	d, ok3 := digits(b[8:], 2)
	h, ok4 := digits(b[11:], 2)
	mi, ok5 := digits(b[14:], 2)
	s, ok6 := digits(b[17:], 2)
	if !(ok1 && ok2 && ok3 && ok4 && ok5 && ok6) || mo < 1 || mo > 12 || d < 1 || d > 31 || h > 23 || mi > 59 || s > 59 {
		return 0, false
	}
	p := 19
	micro := 0
	if p < len(b) && b[p] == '.' {
		p++
		n := 0
		for p < len(b) && b[p] >= '0' && b[p] <= '9' {
			if n < 6 {
				micro = micro*10 + int(b[p]-'0')
				n++
			}
			p++
		}
		if n == 0 {
			return 0, false
		}
		for ; n < 6; n++ {
			micro *= 10
		}
	}
	offset := int64(0)
	switch {
	case p == len(b):
		return 0, false // no zone: local time, left to the slow path
	case b[p] == 'Z' && p+1 == len(b):
	case (b[p] == '+' || b[p] == '-') && p+6 == len(b) && b[p+3] == ':':
		oh, ok1 := digits(b[p+1:], 2)
		om, ok2 := digits(b[p+4:], 2)
		if !ok1 || !ok2 {
			return 0, false
		}
		offset = int64(oh*3600 + om*60)
		if b[p] == '-' {
			offset = -offset
		}
	default:
		return 0, false
	}
	secs := daysFromCivil(y, mo, d)*86400 + int64(h*3600+mi*60+s) - offset
	return secs*1_000_000 + int64(micro), true
}

// streamState builds the events of one stream line by line.
type streamState struct {
	stream  *Stream
	prevTS  float64
	hasPrev bool
}

// Parser reads transcripts. It owns a fastjson parser, so it is not safe for concurrent use: make one per goroutine.
type Parser struct {
	p    fastjson.Parser
	opts Options
}

// NewParser returns a Parser with the given options.
func NewParser(opts Options) *Parser { return &Parser{opts: opts} }

// LoadFile reads one transcript file.
func (ps *Parser) LoadFile(path string) (*File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ps.Parse(data), nil
}

// Parse reads transcript bytes. A line that is not valid JSON (the partial last line of a file Claude Code is
// still writing) is skipped.
func (ps *Parser) Parse(data []byte) *File {
	if Codex {
		return ps.parseCodex(data)
	}
	f := &File{}
	states := map[string]*streamState{}
	for len(data) > 0 {
		var line []byte
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			line, data = data[:i], data[i+1:]
		} else {
			line, data = data, nil
		}
		ps.addLine(f, states, line)
	}
	return f
}

var typeFirst = []byte(`{"type":"`)

// skippableByPrefix reports whether a line starts with `{"type":"<name>"` and <name> is neither "user" nor
// "assistant". The parser drops such a line without touching any state, so it does not need to be parsed:
// about a fifth of the bytes of a transcript (api-request*, queue-operation, file-history-snapshot, ...) are
// lines like that. Anything unusual (an escape, a long name, a type that is read) falls back to a full parse.
func skippableByPrefix(line []byte) bool {
	if !bytes.HasPrefix(line, typeFirst) {
		return false
	}
	rest := line[len(typeFirst):]
	q := bytes.IndexByte(rest[:min(len(rest), 40)], '"')
	if q <= 0 {
		return false
	}
	name := rest[:q]
	if bytes.IndexByte(name, '\\') >= 0 {
		return false
	}
	return string(name) != "user" && string(name) != "assistant"
}

func (ps *Parser) addLine(f *File, states map[string]*streamState, line []byte) {
	if len(bytes.TrimSpace(line)) == 0 {
		return
	}
	if !ps.opts.NoPrefilter && skippableByPrefix(line) {
		return
	}
	v, err := ps.p.ParseBytes(line)
	if err != nil || v.Type() != fastjson.TypeObject {
		return
	}
	typ := v.GetStringBytes("type")
	isAssistant := string(typ) == "assistant"
	if !isAssistant && string(typ) != "user" {
		return
	}
	tsText := v.GetStringBytes("timestamp")
	if len(tsText) == 0 {
		return
	}
	ts, ok := ParseTS(tsText)
	if !ok {
		return
	}
	if f.MinTS == 0 || ts < f.MinTS {
		f.MinTS = ts
	}
	if ts > f.MaxTS {
		f.MaxTS = ts
	}
	if ts < ps.opts.Since || ts > ps.opts.Until {
		return
	}
	name := "main"
	if truthy(v.Get("isSidechain")) {
		name = "side:" + str(v.Get("agentId"))
	}
	st := states[name]
	if st == nil {
		st = &streamState{stream: &Stream{Name: name}}
		states[name] = st
		f.Streams = append(f.Streams, st.stream)
	}
	if st.stream.CWD == "" {
		st.stream.CWD = str(v.Get("cwd"))
	}
	if isAssistant {
		ps.addAssistant(st, v, ts)
	} else {
		ps.addUser(st, v, ts)
	}
	st.prevTS, st.hasPrev = ts, true
}

func (ps *Parser) addAssistant(st *streamState, v *fastjson.Value, ts float64) {
	msg := v.Get("message")
	req := str(v.Get("requestId"))
	if req == "" {
		req = str(msg.Get("id"))
	}
	if req == "" {
		req = str(v.Get("uuid"))
	}
	events := st.stream.Events
	var turn *Event
	if n := len(events); n > 0 && events[n-1].Kind == KindTurn && events[n-1].Req == req {
		turn = &events[n-1]
	} else {
		start := ts
		if st.hasPrev {
			start = st.prevTS
		}
		st.stream.Events = append(events, Event{Kind: KindTurn, Req: req, Start: start, End: ts,
			Model: str(msg.Get("model")), Effort: str(v.Get("effort"))})
		turn = &st.stream.Events[len(st.stream.Events)-1]
	}
	turn.End = math.Max(turn.End, ts)
	if usage := msg.Get("usage"); usage != nil {
		if out := num(usage.Get("output_tokens")); out > turn.Out {
			turn.Out = out
		}
		ctx := num(usage.Get("input_tokens")) + num(usage.Get("cache_read_input_tokens")) + num(usage.Get("cache_creation_input_tokens"))
		if ctx > turn.Ctx {
			turn.Ctx = ctx
		}
	}
	content := msg.Get("content")
	if content == nil || content.Type() != fastjson.TypeArray {
		return
	}
	blocks, _ := content.Array()
	for _, b := range blocks {
		if b.Type() != fastjson.TypeObject || string(b.GetStringBytes("type")) != "tool_use" {
			continue
		}
		t := Tool{ID: str(b.Get("id")), Name: str(b.Get("name")), TS: ts}
		if in := b.Get("input"); in != nil && in.Type() == fastjson.TypeObject {
			t.Command = str(in.Get("command"))
			t.Background = truthy(in.Get("run_in_background"))
			t.AgentName = str(in.Get("name"))
			if EditTools[t.Name] {
				t.WrittenLines = WrittenLines(in)
			}
		}
		turn.Tools = append(turn.Tools, t)
	}
}

// contentText returns the text of a tool_result block's content (a string or a list of text blocks).
func contentText(block *fastjson.Value) []byte {
	c := block.Get("content")
	if c == nil {
		return nil
	}
	switch c.Type() {
	case fastjson.TypeString:
		b, _ := c.StringBytes()
		return b
	case fastjson.TypeArray:
		items, _ := c.Array()
		var out []byte
		first := true
		for _, it := range items {
			if it.Type() != fastjson.TypeObject {
				continue
			}
			if !first {
				out = append(out, '\n')
			}
			first = false
			out = append(out, it.GetStringBytes("text")...)
		}
		return out
	}
	return nil
}

// messageText is the text of a message whose content is a string or a list of blocks.
func messageText(content *fastjson.Value) string {
	if content == nil {
		return ""
	}
	switch content.Type() {
	case fastjson.TypeString:
		b, _ := content.StringBytes()
		return string(b)
	case fastjson.TypeArray:
		items, _ := content.Array()
		var parts []string
		for _, it := range items {
			if it.Type() == fastjson.TypeObject && string(it.GetStringBytes("type")) == "text" {
				parts = append(parts, string(it.GetStringBytes("text")))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

func (ps *Parser) addUser(st *streamState, v *fastjson.Value, ts float64) {
	msg := v.Get("message")
	content := msg.Get("content")
	var results []*fastjson.Value
	if content != nil && content.Type() == fastjson.TypeArray {
		items, _ := content.Array()
		for _, b := range items {
			if b.Type() == fastjson.TypeObject && string(b.GetStringBytes("type")) == "tool_result" {
				results = append(results, b)
			}
		}
	}
	if len(results) > 0 {
		prompted, denied := PermissionFlags(v)
		ev := Event{Kind: KindResult, TS: ts, Results: make([]Result, 0, len(results))}
		for _, b := range results {
			text := contentText(b)
			ev.Results = append(ev.Results, Result{ID: str(b.Get("tool_use_id")), Error: truthy(b.Get("is_error")),
				Text: tailRunes(text, ResultTextChars), Prompted: prompted, Denied: denied, Launched: isLaunchLine(v, text)})
		}
		st.stream.Events = append(st.stream.Events, ev)
		return
	}
	if truthy(v.Get("isMeta")) {
		if text := messageText(content); IsNotice(v, text) {
			st.stream.Events = append(st.stream.Events, systemEvent(v, ts, text))
		}
		return
	}
	text := messageText(content)
	if IsSystemLine(v, text) {
		st.stream.Events = append(st.stream.Events, systemEvent(v, ts, text))
		return
	}
	if rest, found := stripReminders(text); found {
		if strings.TrimSpace(rest) == "" && originKind(v) != "human" {
			st.stream.Events = append(st.stream.Events, Event{Kind: KindSystem, TS: ts})
			return
		}
		text = rest
	}
	st.stream.Events = append(st.stream.Events, Event{Kind: KindHuman, TS: ts, Text: headRunes(text, HumanTextChars)})
}

func systemEvent(v *fastjson.Value, ts float64, text string) Event {
	return Event{Kind: KindSystem, TS: ts, ToolUseID: noticeToolID(text), Teammate: teammateID(text), Notice: IsNotice(v, text)}
}

const reminderOpen, reminderClose = "<system-reminder>", "</system-reminder>"

// stripReminders removes every <system-reminder>...</system-reminder> block, which Claude Code adds to user
// messages (hook output, file-change notices, task reminders). found reports whether there was any.
func stripReminders(text string) (rest string, found bool) {
	if !strings.Contains(text, reminderOpen) {
		return text, false
	}
	var b strings.Builder
	for {
		i := strings.Index(text, reminderOpen)
		if i < 0 {
			break
		}
		j := strings.Index(text[i:], reminderClose)
		if j < 0 {
			break // an unclosed block is left as it is
		}
		found = true
		b.WriteString(text[:i])
		text = text[i+j+len(reminderClose):]
	}
	b.WriteString(text)
	return strings.TrimLeftFunc(b.String(), unicode.IsSpace), found
}
