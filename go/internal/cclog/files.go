package cclog

import (
	"bufio"
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/valyala/fastjson"
)

// Where Claude Code keeps transcripts, and where the estimator keeps its own data. Tests point both at a temp folder.
var (
	ProjectsDir = envOr("ATE_PROJECTS_DIR", homeJoin(".claude", "projects"))
	DataDir     = envOr("ATE_DATA_DIR", homeJoin(".claude", "claude-howlong"))
)

// envOr lets a trial run point the program at another folder without touching the real history.
func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

func homeJoin(parts ...string) string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "."
	}
	return filepath.Join(append([]string{home}, parts...)...)
}

// FindTranscripts lists the .jsonl files under ProjectsDir modified at or after sinceTS (Unix seconds), sorted by path.
func FindTranscripts(sinceTS float64) []string {
	var found []string
	_ = filepath.WalkDir(ProjectsDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".jsonl") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if float64(info.ModTime().UnixNano())/1e9 >= sinceTS {
			found = append(found, path)
		}
		return nil
	})
	sort.Strings(found)
	return found
}

// TranscriptCWD is the normalized working folder of a transcript, from its first maxLines lines.
func TranscriptCWD(path string, maxLines int) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 1<<20)
	var p fastjson.Parser
	for i := 0; i < maxLines; i++ {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, []byte(`"cwd"`)) {
			if v, perr := p.ParseBytes(line); perr == nil {
				if cwd := str(v.Get("cwd")); cwd != "" {
					return NormPath(cwd)
				}
			}
		}
		if err != nil {
			break
		}
	}
	return ""
}

// TurnSettings is the model, effort and context of a session's newest model turn.
type TurnSettings struct {
	Model  string
	Effort string
	Ctx    int64
}

// LatestTurnSettings returns the settings of the newest model turn in this project's most recently written
// main transcript: the session that is asking for an estimate. Empty values when there is none.
func LatestTurnSettings(project string, maxFiles int, tailBytes int64) TurnSettings {
	var found TurnSettings
	entries, _ := filepath.Glob(filepath.Join(ProjectsDir, "*", "*.jsonl"))
	type item struct {
		path string
		mod  time.Time
	}
	var files []item
	for _, p := range entries {
		if info, err := os.Stat(p); err == nil {
			files = append(files, item{p, info.ModTime()})
		}
	}
	sort.Slice(files, func(i, j int) bool { return files[i].mod.After(files[j].mod) })
	if len(files) > maxFiles {
		files = files[:maxFiles]
	}
	want := NormPath(project)
	var p fastjson.Parser
	for _, it := range files {
		if TranscriptCWD(it.path, 200) != want {
			continue
		}
		data := readTail(it.path, tailBytes)
		lines := bytes.Split(data, []byte{'\n'})
		for i := len(lines) - 1; i >= 0; i-- {
			line := lines[i]
			if !bytes.Contains(line, []byte(`"assistant"`)) {
				continue
			}
			v, err := p.ParseBytes(line)
			if err != nil || v.Type() != fastjson.TypeObject || str(v.Get("type")) != "assistant" || truthy(v.Get("isSidechain")) {
				continue
			}
			msg := v.Get("message")
			model := str(msg.Get("model"))
			if model != "" && !strings.HasPrefix(model, "<") {
				usage := msg.Get("usage")
				ctx := num(usage.Get("input_tokens")) + num(usage.Get("cache_read_input_tokens")) + num(usage.Get("cache_creation_input_tokens"))
				return TurnSettings{Model: model, Effort: str(v.Get("effort")), Ctx: ctx}
			}
		}
		return found
	}
	return found
}

func readTail(path string, tail int64) []byte {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil
	}
	if off := info.Size() - tail; off > 0 {
		_, _ = f.Seek(off, io.SeekStart)
	}
	data, _ := io.ReadAll(f)
	return data
}
