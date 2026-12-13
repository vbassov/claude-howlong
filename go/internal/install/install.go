// Package install puts the estimator into ~/.claude (agent, /estimate-here, the Stop hook, the CLAUDE.md rule) and
// takes it out again. In plugin mode Claude Code loads the agent, the command and the
// hooks itself, and only Sync runs (at session start).
package install

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"claude-howlong/internal/cclog"
)

//go:embed assets/time-estimator.md assets/estimate-here.md
var assets embed.FS

// ClaudeDir is the user's Claude Code folder. ATE_CLAUDE_DIR points a trial run somewhere else.
var ClaudeDir = envOr("ATE_CLAUDE_DIR", homeJoin(".claude"))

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

const (
	agentFile   = "time-estimator.md"
	commandFile = "estimate-here.md"
	RuleStart   = "<!-- claude-howlong:start -->"
	RuleEnd     = "<!-- claude-howlong:end -->"
)

// Rule is the block added to ~/.claude/CLAUDE.md (replaced in place when installing again).
const Rule = RuleStart + `
## Time estimates
- When the user asks how long a task will take, delegate to the ` + "`time-estimator`" + ` agent (or run ` + "`/estimate-here`" + ` when the work should continue in this session). Never give minutes from your own judgment.
- Answer with its one-line result first, in your OWN reply (the user must never have to expand the agent's output): minutes AND clock time, each with its range - "About N min (done about HH:MM), likely A-B min (HH:MM-HH:MM), counted from HH:MM". Several parts (agents, steps): a table Part | About (min) | Range (min) | Done at | Range (clock), plus a total row. Then at most a few short lines on what drives the range. If time has passed since the estimate, also say how many minutes are left from now.
- Scoring is automatic (Stop hook ` + "`ate autoscore`" + `). Never ask the user to run estimator commands.
` + RuleEnd + "\n"

// Asset returns an embedded file (the agent text or the command text).
func Asset(name string) ([]byte, error) { return assets.ReadFile("assets/" + name) }

// ExeName is the program's file name on this system.
func ExeName() string {
	if runtime.GOOS == "windows" {
		return "ate.exe"
	}
	return "ate"
}

// BinPath is where the installed program lives: inside the data folder, so the agent can call it by a fixed path.
func BinPath() string { return filepath.Join(cclog.DataDir, "bin", ExeName()) }

// HookCommand is the Stop hook's command. A bare executable path reads the same in bash and in PowerShell (a quoted
// one would be a string in PowerShell); it is quoted only when it contains spaces.
func HookCommand(bin string) string {
	p := filepath.ToSlash(bin)
	if strings.Contains(p, " ") {
		p = `"` + p + `"`
	}
	return p + " autoscore"
}

// ours says whether a settings.json hook command is this program's Stop hook.
func ours(command string) bool {
	c := strings.ReplaceAll(strings.ReplaceAll(command, `"`, ""), `\`, "/")
	c = strings.TrimSpace(c)
	return strings.HasSuffix(c, "/bin/ate autoscore") || strings.HasSuffix(c, "/bin/ate.exe autoscore")
}

// Options are what `ate install` can leave out.
type Options struct{ NoHook, NoRule bool }

// Install copies the agent and command into ~/.claude, puts the program and the agent text into the data folder,
// registers the Stop hook and adds the CLAUDE.md rule. self is the running program (copied into the data folder
// unless it is already there). It is safe to run again.
func Install(self string, o Options, out io.Writer) error {
	for name, dir := range map[string]string{agentFile: "agents", commandFile: "commands"} {
		data, err := Asset(name)
		if err != nil {
			return err
		}
		if err := writeIfChanged(filepath.Join(ClaudeDir, dir, name), data); err != nil {
			return err
		}
	}
	if err := syncData(self); err != nil {
		return err
	}
	fmt.Fprintf(out, "Installed agent, /estimate-here and the program -> %s\n", cclog.DataDir)
	if !o.NoHook {
		if err := registerHook(HookCommand(BinPath()), out); err != nil {
			return err
		}
	}
	if !o.NoRule {
		if err := addRule(out); err != nil {
			return err
		}
	}
	return nil
}

// Sync is the plugin's session-start step: keep the agent text that /estimate-here reads current. It reports whether the
// rates were never measured. It never touches settings.json or CLAUDE.md.
func Sync() (needsCalibration bool, err error) {
	if err := syncData(""); err != nil {
		return false, err
	}
	_, err = os.Stat(filepath.Join(cclog.DataDir, "rates.json"))
	return errors.Is(err, os.ErrNotExist), nil
}

func syncData(self string) error {
	if err := os.MkdirAll(filepath.Join(cclog.DataDir, "bin"), 0o755); err != nil {
		return err
	}
	text, err := Asset(agentFile)
	if err != nil {
		return err
	}
	if err := writeIfChanged(filepath.Join(cclog.DataDir, agentFile), text); err != nil {
		return err
	}
	if self != "" {
		if err := copyProgram(self, BinPath()); err != nil {
			return err
		}
	}
	return nil
}

// writeIfChanged writes a file (and its folder) only when its content differs.
func writeIfChanged(path string, data []byte) error {
	if old, err := os.ReadFile(path); err == nil && string(old) == string(data) {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeAtomic(path, data, 0o644)
}

// writeAtomic writes next to the target and renames, so a reader never sees half a file.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(data)
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	_ = os.Chmod(tmp.Name(), mode)
	return replaceFile(tmp.Name(), path)
}

// replaceFile moves tmp over dest. Windows will not replace a program that is running, but it does let it be
// renamed: the old copy is moved aside (and removed next time).
func replaceFile(tmp, dest string) error {
	_ = os.Remove(dest + ".old")
	if err := os.Rename(tmp, dest); err == nil {
		return nil
	}
	if err := os.Rename(dest, dest+".old"); err != nil && !errors.Is(err, os.ErrNotExist) {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// copyProgram puts the running program at dest, unless it is already there.
func copyProgram(self, dest string) error {
	if a, err := os.Stat(self); err == nil {
		if b, err := os.Stat(dest); err == nil && os.SameFile(a, b) {
			return nil
		}
	}
	data, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	return writeAtomic(dest, data, 0o755)
}

// ---------- ~/.claude/settings.json ----------

func settingsPath() string { return filepath.Join(ClaudeDir, "settings.json") }

func loadSettings() (*object, error) {
	data, err := os.ReadFile(settingsPath())
	if errors.Is(err, os.ErrNotExist) {
		return newObject(), nil
	}
	if err != nil {
		return nil, err
	}
	o, err := parseObject(data)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON, so it was left alone: %w", settingsPath(), err)
	}
	return o, nil
}

func saveSettings(o *object) error {
	path := settingsPath()
	if old, err := os.ReadFile(path); err == nil {
		if err := os.WriteFile(strings.TrimSuffix(path, ".json")+".json.bak", old, 0o644); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return writeAtomic(path, o.encode(), 0o644)
}

func commandOf(h *object) string {
	s, _ := h.vals["command"].(string)
	return s
}

// registerHook adds the Stop hook, or corrects the command of the one that is there (the program moved). Hooks of this program found twice are reduced to one.
func registerHook(command string, out io.Writer) error {
	root, err := loadSettings()
	if err != nil {
		return err
	}
	hooks := root.child("hooks")
	stop, _ := hooks.vals["Stop"].([]any)
	found, changed := false, false
	var groups []any
	for _, g := range stop {
		group, ok := g.(*object)
		if !ok {
			groups = append(groups, g)
			continue
		}
		list, _ := group.vals["hooks"].([]any)
		kept := make([]any, 0, len(list))
		for _, h := range list {
			if ho, ok := h.(*object); ok && ours(commandOf(ho)) {
				if found { // a second copy would score every task twice
					changed = true
					continue
				}
				found = true
				if commandOf(ho) != command {
					ho.set("command", command)
					changed = true
				}
			}
			kept = append(kept, h)
		}
		if len(kept) == 0 && len(list) > 0 {
			continue // the group held only a duplicate
		}
		if len(kept) != len(list) {
			group.set("hooks", kept)
		}
		groups = append(groups, g)
	}
	if !found {
		h := newObject()
		h.set("type", "command")
		h.set("command", command)
		h.set("timeout", 120)
		h.set("async", true)
		group := newObject()
		group.set("hooks", []any{h})
		groups = append(groups, group)
		changed = true
	}
	if !changed {
		fmt.Fprintln(out, "Stop hook already registered")
		return nil
	}
	hooks.set("Stop", groups)
	if err := saveSettings(root); err != nil {
		return err
	}
	fmt.Fprintf(out, "Registered the Stop hook -> %s (backup: settings.json.bak)\n", settingsPath())
	return nil
}

// removeHook takes this program's Stop hook out of settings.json.
func removeHook(out io.Writer) error {
	root, err := loadSettings()
	if err != nil {
		return err
	}
	hooks, ok := root.vals["hooks"].(*object)
	if !ok {
		return nil
	}
	stop, _ := hooks.vals["Stop"].([]any)
	changed := false
	var groups []any
	for _, g := range stop {
		group, ok := g.(*object)
		if !ok {
			groups = append(groups, g)
			continue
		}
		list, _ := group.vals["hooks"].([]any)
		kept := make([]any, 0, len(list))
		for _, h := range list {
			if ho, ok := h.(*object); ok && ours(commandOf(ho)) {
				changed = true
				continue
			}
			kept = append(kept, h)
		}
		if len(kept) == 0 && len(list) > 0 {
			continue
		}
		if len(kept) != len(list) {
			group.set("hooks", kept)
		}
		groups = append(groups, g)
	}
	if !changed {
		return nil
	}
	if len(groups) > 0 {
		hooks.set("Stop", groups)
	} else {
		hooks.delete("Stop")
		if len(hooks.keys) == 0 {
			root.delete("hooks")
		}
	}
	if err := saveSettings(root); err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed the Stop hook from %s (backup: settings.json.bak)\n", settingsPath())
	return nil
}

// ---------- ~/.claude/CLAUDE.md ----------

var ruleBlock = regexp.MustCompile(`(?s)\n*` + regexp.QuoteMeta(RuleStart) + `.*?` + regexp.QuoteMeta(RuleEnd) + `\n?`)

func claudeMD() string { return filepath.Join(ClaudeDir, "CLAUDE.md") }

// readMD reads CLAUDE.md with plain newlines and says whether the file used CRLF, so it can be written back the same way.
func readMD() (text string, crlf bool, err error) {
	data, err := os.ReadFile(claudeMD())
	if errors.Is(err, os.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	text = string(data)
	crlf = strings.Contains(text, "\r\n")
	return strings.ReplaceAll(text, "\r\n", "\n"), crlf, nil
}

func writeMD(text string, crlf bool) error {
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	if err := os.MkdirAll(ClaudeDir, 0o755); err != nil {
		return err
	}
	return writeAtomic(claudeMD(), []byte(text), 0o644)
}

func addRule(out io.Writer) error {
	text, crlf, err := readMD()
	if err != nil {
		return err
	}
	var updated string
	if loc := ruleBlock.FindStringIndex(text); loc != nil {
		lead := ""
		if loc[0] > 0 {
			lead = "\n\n"
		}
		updated = text[:loc[0]] + lead + Rule + text[loc[1]:]
	} else {
		updated = Rule
		if strings.TrimSpace(text) != "" {
			updated = strings.TrimRight(text, "\n") + "\n\n" + Rule
		}
	}
	if updated == text {
		return nil
	}
	if err := writeMD(updated, crlf); err != nil {
		return err
	}
	fmt.Fprintf(out, "Added the time-estimate rule -> %s\n", claudeMD())
	return nil
}

func removeRule(out io.Writer) error {
	text, crlf, err := readMD()
	if err != nil || !ruleBlock.MatchString(text) {
		return err
	}
	updated := strings.TrimRight(ruleBlock.ReplaceAllLiteralString(text, "\n"), "\n") + "\n"
	if strings.TrimSpace(updated) == "" {
		updated = ""
	}
	if err := writeMD(updated, crlf); err != nil {
		return err
	}
	fmt.Fprintf(out, "Removed the time-estimate rule from %s\n", claudeMD())
	return nil
}

// ---------- uninstall ----------

// Uninstall removes everything Install added. Your estimate history stays unless purge is set.
func Uninstall(purge bool, out io.Writer) error {
	if err := removeHook(out); err != nil {
		return err
	}
	if err := removeRule(out); err != nil {
		return err
	}
	for _, p := range []string{filepath.Join(ClaudeDir, "agents", agentFile), filepath.Join(ClaudeDir, "commands", commandFile)} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if purge {
		removeTree(cclog.DataDir)
		if _, err := os.Stat(cclog.DataDir); err == nil {
			fmt.Fprintf(out, "Removed the agent and /estimate-here; part of %s could not be deleted (the running program?). Delete that folder by hand.\n", cclog.DataDir)
		} else {
			fmt.Fprintf(out, "Removed the agent, /estimate-here and %s (the program and all estimate data)\n", cclog.DataDir)
		}
		return nil
	}
	_ = os.Remove(filepath.Join(cclog.DataDir, agentFile))
	removeTree(filepath.Join(cclog.DataDir, "bin"))
	fmt.Fprintf(out, "Removed the agent, /estimate-here and the program. Your estimate data stays in %s (-purge deletes it).\n", cclog.DataDir)
	return nil
}

// removeTree deletes a folder. A running program on Windows cannot be deleted but can be renamed, so it is moved
// aside first and the rest goes.
func removeTree(dir string) {
	if os.RemoveAll(dir) == nil {
		return
	}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.EqualFold(filepath.Base(p), ExeName()) {
			_ = os.Rename(p, p+".old")
		}
		return nil
	})
	_ = os.RemoveAll(dir)
}
