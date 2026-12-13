package cclog

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Shell command analysis. RE2 cannot express two of the patterns needed (lookaround and a backreference), and
// hand scanners were measured faster for the others, so everything here is a scanner. Each function names the
// regular expression it implements.

func isWordRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }

// splitSteps splits on `&&|\|\|?|;|\n` and returns the non-empty trimmed parts.
func splitSteps(s string) []string {
	var out []string
	start := 0
	add := func(end int) {
		if part := strings.TrimSpace(s[start:end]); part != "" {
			out = append(out, part)
		}
	}
	for i := 0; i < len(s); {
		switch c := s[i]; {
		case c == '&' && i+1 < len(s) && s[i+1] == '&':
			add(i)
			i += 2
			start = i
		case c == '|':
			add(i)
			if i+1 < len(s) && s[i+1] == '|' {
				i += 2
			} else {
				i++
			}
			start = i
		case c == ';' || c == '\n':
			add(i)
			i++
			start = i
		default:
			i++
		}
	}
	add(len(s))
	return out
}

// replaceQuoted replaces every match of `"(?:\\.|[^"\\])*"|'[^']*'` with `""`. In that regex `.` does not
// match a newline, so a backslash before a newline (or at the end) makes the double-quoted match fail.
func replaceQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '"':
			j, ok := i+1, false
		scan:
			for j < len(s) {
				switch s[j] {
				case '"':
					ok = true
					break scan
				case '\\':
					if j+1 >= len(s) || s[j+1] == '\n' {
						break scan
					}
					j += 2
				default:
					j++
				}
			}
			if ok {
				b.WriteString(s[last:i])
				b.WriteString(`""`)
				i = j + 1
				last = i
			} else {
				i++
			}
		case '\'':
			k := i + 1
			for k < len(s) && s[k] != '\'' {
				k++
			}
			if k < len(s) {
				b.WriteString(s[last:i])
				b.WriteString(`""`)
				i = k + 1
				last = i
			} else {
				i++
			}
		default:
			i++
		}
	}
	b.WriteString(s[last:])
	return b.String()
}

// removeHeredocs deletes every match of
//
//	<<-?\s*['"]?(\w+)['"]?[^\n]*\n.*?\n\1\b      (DOTALL)
//
// i.e. a heredoc from its `<<WORD` marker through the line that holds WORD again. The body needs at least one
// newline after the marker line, exactly like the regex.
func removeHeredocs(s string) string {
	if !strings.Contains(s, "<<") {
		return s
	}
	var b strings.Builder
	last := 0
	for i := 0; i+1 < len(s); {
		if s[i] != '<' || s[i+1] != '<' {
			i++
			continue
		}
		if end, ok := heredocAt(s, i); ok {
			b.WriteString(s[last:i])
			i = end
			last = end
			continue
		}
		i++
	}
	b.WriteString(s[last:])
	return b.String()
}

// heredocAt tries to match the heredoc pattern at s[i:] ("<<" is known to be there) and returns the end of the match.
func heredocAt(s string, i int) (int, bool) {
	p := i + 2
	if p < len(s) && s[p] == '-' {
		p++
	}
	// \s*: Unicode whitespace, newlines included.
	for p < len(s) {
		r, size := decodeRune(s, p)
		if !unicode.IsSpace(r) {
			break
		}
		p += size
	}
	if p < len(s) && (s[p] == '\'' || s[p] == '"') {
		p++
	}
	// (\w+) is greedy but the regex backtracks to shorter words when the rest does not match.
	wordStart := p
	wordEnd := p
	for wordEnd < len(s) {
		r, size := decodeRune(s, wordEnd)
		if !isWordRune(r) {
			break
		}
		wordEnd += size
	}
	if wordEnd == wordStart {
		return 0, false
	}
	// Candidate end offsets of the word, longest first, each on a rune boundary.
	var ends []int
	for e := wordStart; e < wordEnd; {
		_, size := decodeRune(s, e)
		e += size
		ends = append(ends, e)
	}
	for k := len(ends) - 1; k >= 0; k-- {
		word := s[wordStart:ends[k]]
		q := ends[k]
		// ['"]? then [^\n]*: together they swallow the rest of the line whether or not a quote is there.
		nl := strings.IndexByte(s[q:], '\n')
		if nl < 0 {
			continue
		}
		bodyStart := q + nl + 1
		// .*? then \n + word + \b : the first later line break followed by the word and a non-word rune.
		search := bodyStart
		for search <= len(s) {
			rel := strings.IndexByte(s[search:], '\n')
			if rel < 0 {
				break
			}
			at := search + rel + 1
			if strings.HasPrefix(s[at:], word) {
				after := at + len(word)
				if after >= len(s) {
					return after, true
				}
				r, _ := decodeRune(s, after)
				if !isWordRune(r) {
					return after, true
				}
			}
			search = at
			if at >= len(s) {
				break
			}
		}
	}
	return 0, false
}

func decodeRune(s string, i int) (rune, int) { return utf8.DecodeRuneInString(s[i:]) }

func isRedirection(w string) bool {
	if strings.HasPrefix(w, "<") || strings.HasPrefix(w, "&>") {
		return true
	}
	if len(w) > 0 && w[0] == '>' {
		return true
	}
	return len(w) > 1 && w[0] >= '0' && w[0] <= '9' && w[1] == '>'
}

func isAssignment(w string) bool {
	// ^[A-Za-z_][A-Za-z0-9_]*=
	if w == "" {
		return false
	}
	c := w[0]
	if !(c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
		return false
	}
	for i := 1; i < len(w); i++ {
		c = w[i]
		switch {
		case c == '=':
			return true
		case c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9'):
		default:
			return false
		}
	}
	return false
}

// startsWithWord reports whether s starts (case-insensitively) with one of the words and the next rune is not a
// word character, i.e. `(?i)(w1|w2|...)\b`. Used for `cd`, `export`...
func startsWithWord(s string, words ...string) bool {
	for _, w := range words {
		if len(s) >= len(w) && strings.EqualFold(s[:len(w)], w) {
			if len(s) == len(w) {
				return true
			}
			r, _ := decodeRune(s, len(w))
			if !isWordRune(r) {
				return true
			}
		}
	}
	return false
}

// startsWithToken is `(?i)(w1|w2|...)(\s|$)`.
func startsWithToken(s string, words ...string) bool {
	for _, w := range words {
		if len(s) >= len(w) && strings.EqualFold(s[:len(w)], w) {
			if len(s) == len(w) {
				return true
			}
			r, _ := decodeRune(s, len(w))
			if unicode.IsSpace(r) {
				return true
			}
		}
	}
	return false
}

// CommandKeys returns the lookup keys for a shell command: its main step's first 3 words, then first 2 words.
func CommandKeys(command string) []string {
	steps := splitSteps(command)
	main := ""
	for _, s := range steps {
		if !startsWithWord(s, "cd", "pushd", "set", "export", "source") {
			main = s
			break
		}
	}
	var words []string
	for _, w := range strings.Fields(main) {
		if isRedirection(w) {
			continue
		}
		words = append(words, strings.ToLower(strings.Trim(w, "\"'")))
	}
	for len(words) > 0 && isAssignment(words[0]) {
		words = words[1:]
	}
	var keys []string
	seen := map[string]bool{}
	for _, n := range []int{3, 2} {
		if len(words) >= n {
			k := strings.Join(words[:n], " ")
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	if len(keys) == 0 && len(words) > 0 {
		return words[:1]
	}
	return keys
}

// IsQuickCommand is true when every step of a shell command is a read-only utility (ls, grep, sed -n, git
// status/log/diff...). A command substitution may hide any work, so it is never quick.
func IsQuickCommand(command string) bool {
	if strings.Contains(command, "$(") || strings.Contains(command, "`") {
		return false
	}
	text := replaceQuoted(removeHeredocs(command))
	var steps []string
	for _, s := range splitSteps(text) {
		s = trimStepKeywords(s)
		if startsWithToken(s, "cd", "pushd", "popd", "set", "export", "source", "for", "done", "fi", "esac", "}", ")") {
			continue
		}
		steps = append(steps, s)
	}
	if len(steps) == 0 {
		return false
	}
	for _, s := range steps {
		if !quickStep(s) {
			return false
		}
	}
	return true
}

var stepKeywords = []string{"do", "then", "else", "if", "while", "until", "!", "{", "("}

// trimStepKeywords is re.sub(r"^(?:(?:do|then|else|if|while|until|!|\{|\()\s+)+", "", s).
func trimStepKeywords(s string) string {
	for {
		matched := false
		for _, kw := range stepKeywords {
			if strings.HasPrefix(s, kw) && len(s) > len(kw) {
				r, size := decodeRune(s, len(kw))
				if unicode.IsSpace(r) {
					rest := s[len(kw)+size:]
					for len(rest) > 0 {
						r2, size2 := decodeRune(rest, 0)
						if !unicode.IsSpace(r2) {
							break
						}
						rest = rest[size2:]
					}
					s = rest
					matched = true
					break
				}
			}
		}
		if !matched {
			return s
		}
	}
}

func quickStep(step string) bool {
	var words []string
	for _, w := range strings.Fields(step) {
		if !isRedirection(w) {
			words = append(words, w)
		}
	}
	for len(words) > 0 && isAssignment(words[0]) {
		words = words[1:]
	}
	if len(words) == 0 {
		return true
	}
	name := strings.Trim(words[0], "\"'")
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndexByte(name, '/'); i >= 0 {
		name = name[i+1:]
	}
	name = strings.ToLower(name)
	if name != "git" {
		return QuickCommandWords[name]
	}
	rest := words[1:]
	for len(rest) > 0 && strings.HasPrefix(rest[0], "-") {
		flag := rest[0]
		rest = rest[1:]
		if (flag == "-C" || flag == "-c") && len(rest) > 0 {
			rest = rest[1:]
		}
	}
	return len(rest) > 0 && QuickGitSubcommands[strings.ToLower(rest[0])]
}

// failureMarkers matches the output of a failed test run, build or script. It is only consulted when a pipe or
// `;` hid the exit status, and a cheap substring check runs first because most outputs hold none of the words.
var failureMarkers = regexp.MustCompile(`(?m)Traceback \(most recent call last\)|^FAILED\b|\bFAILED \(|^--- FAIL|^FAIL\b|\b[1-9][0-9]* (?:failed|failing)\b|npm ERR!|\berror(?:\[E[0-9]+\]| TS[0-9]+)?: |^[A-Za-z0-9_]*Error: |^Exit code [1-9]`)

var failureHints = []string{"Traceback", "FAIL", "failed", "failing", "npm ERR!", "rror", "Exit code"}

// MaskedStatus: `(?<!\|)\|(?!\|)|;|\|\|` matches any pipe or semicolon, so a plain character test is enough.
func MaskedStatus(command string) bool { return strings.ContainsAny(command, "|;") }

// LooksFailed is a failed run: an error result, or a failure in the output of a command whose exit status was masked.
func LooksFailed(command string, isError bool, text string) bool {
	if isError {
		return true
	}
	if !MaskedStatus(command) || text == "" {
		return false
	}
	hit := false
	for _, h := range failureHints {
		if strings.Contains(text, h) {
			hit = true
			break
		}
	}
	return hit && failureMarkers.MatchString(text)
}

// NormPath turns the same folder written as C:\x, /c/x (Git Bash) or /mnt/c/x (WSL) into c:/x.
func NormPath(path string) string {
	p := strings.ToLower(strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(path), "\\", "/"), "/"))
	rest := p
	if strings.HasPrefix(rest, "/mnt/") {
		rest = rest[4:]
	}
	if len(rest) >= 2 && rest[0] == '/' && rest[1] >= 'a' && rest[1] <= 'z' && (len(rest) == 2 || rest[2] == '/') {
		return rest[1:2] + ":" + rest[2:]
	}
	return p
}
