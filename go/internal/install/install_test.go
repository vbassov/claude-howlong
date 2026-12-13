package install

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claude-howlong/internal/cclog"
)

const (
	userSettings = "{\n  \"model\": \"opus\",\n  \"hooks\": {\n    \"Stop\": [\n      {\n        \"hooks\": [\n          {\n            \"type\": \"command\",\n            \"command\": \"node other.js\",\n            \"timeout\": 15\n          }\n        ]\n      }\n    ]\n  }\n}\n"
	userMD       = "## Mine\n- keep me\n"
)

type env struct {
	t        *testing.T
	claude   string
	data     string
	self     string
	settings string
	md       string
	out      bytes.Buffer
}

func setup(t *testing.T) *env {
	t.Helper()
	root := t.TempDir()
	e := &env{t: t, claude: filepath.Join(root, ".claude")}
	e.data = filepath.Join(e.claude, "claude-howlong")
	e.settings = filepath.Join(e.claude, "settings.json")
	e.md = filepath.Join(e.claude, "CLAUDE.md")
	oldClaude, oldData := ClaudeDir, cclog.DataDir
	ClaudeDir, cclog.DataDir = e.claude, e.data
	t.Cleanup(func() { ClaudeDir, cclog.DataDir = oldClaude, oldData })
	e.self = filepath.Join(root, "download", ExeName())
	e.write(e.self, "the program")
	e.write(e.settings, userSettings)
	e.write(e.md, userMD)
	return e
}

func (e *env) write(path, text string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(path string) string {
	e.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		e.t.Fatal(err)
	}
	return string(data)
}

func (e *env) exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (e *env) install(o Options) {
	e.t.Helper()
	e.out.Reset()
	if err := Install(e.self, o, &e.out); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) uninstall(purge bool) {
	e.t.Helper()
	e.out.Reset()
	if err := Uninstall(purge, &e.out); err != nil {
		e.t.Fatal(err)
	}
}

func TestFullInstallThenUninstallRestoresTheUsersFiles(t *testing.T) {
	e := setup(t)
	e.install(Options{})
	for _, p := range []string{filepath.Join(e.claude, "agents", agentFile), filepath.Join(e.claude, "commands", commandFile),
		filepath.Join(e.data, agentFile), BinPath()} {
		if !e.exists(p) {
			t.Errorf("missing %s", p)
		}
	}
	if got := e.read(BinPath()); got != "the program" {
		t.Errorf("program copy %q", got)
	}
	if s := e.read(e.settings); !strings.Contains(s, "node other.js") || !strings.Contains(s, "bin/"+ExeName()+" autoscore") {
		t.Errorf("settings:\n%s", s)
	}
	if !strings.Contains(e.read(e.md), "ate autoscore") {
		t.Error("the rule does not name the hook")
	}
	e.write(filepath.Join(e.data, "rates.json"), "{}") // the user's data

	e.uninstall(false)
	if got := e.read(e.settings); got != userSettings {
		t.Errorf("settings after uninstall:\n%s", got)
	}
	if got := e.read(e.md); got != userMD {
		t.Errorf("CLAUDE.md after uninstall:\n%q", got)
	}
	for _, p := range []string{filepath.Join(e.claude, "agents", agentFile), filepath.Join(e.claude, "commands", commandFile), BinPath()} {
		if e.exists(p) {
			t.Errorf("%s was left", p)
		}
	}
	entries, _ := os.ReadDir(e.data)
	var names []string
	for _, en := range entries {
		names = append(names, en.Name())
	}
	if strings.Join(names, ",") != "rates.json" {
		t.Errorf("data folder holds %v", names)
	}
}

func TestPurgeDeletesTheDataAndEmptyHookSections(t *testing.T) {
	e := setup(t)
	e.write(e.settings, "{\n  \"model\": \"opus\"\n}\n")
	e.install(Options{})
	e.write(filepath.Join(e.data, "ate.db"), "data")
	e.uninstall(true)
	if e.exists(e.data) {
		t.Error("the data folder is still there")
	}
	if got := e.read(e.settings); got != "{\n  \"model\": \"opus\"\n}\n" {
		t.Errorf("settings %q", got)
	}
}

func TestOptOutsLeaveSettingsAndClaudeMDAlone(t *testing.T) {
	e := setup(t)
	e.install(Options{NoHook: true, NoRule: true})
	if e.read(e.settings) != userSettings || e.read(e.md) != userMD {
		t.Error("an opted-out file changed")
	}
	if !e.exists(BinPath()) {
		t.Error("the program was not installed")
	}
	if e.exists(e.settings + ".bak") {
		t.Error("a backup of an untouched file")
	}
}

func TestRuleInANewClaudeMDHasNoLeadingBlankLines(t *testing.T) {
	e := setup(t)
	os.Remove(e.md)
	e.install(Options{NoHook: true})
	if !strings.HasPrefix(e.read(e.md), RuleStart) {
		t.Errorf("%q", e.read(e.md))
	}
}

func TestInstallingAgainChangesNothingAndKeepsOneRule(t *testing.T) {
	e := setup(t)
	e.install(Options{})
	settings, md := e.read(e.settings), e.read(e.md)
	bak := e.read(e.settings + ".bak")
	e.install(Options{})
	if e.read(e.settings) != settings || e.read(e.md) != md {
		t.Error("a second install changed the files")
	}
	if e.read(e.settings+".bak") != bak {
		t.Error("the backup was rewritten although nothing changed")
	}
	if !strings.Contains(e.out.String(), "already registered") {
		t.Errorf("output %q", e.out.String())
	}
	if n := strings.Count(e.read(e.md), RuleStart); n != 1 {
		t.Errorf("%d rules", n)
	}
}

func TestAMovedProgramUpdatesTheHookCommand(t *testing.T) {
	e := setup(t)
	e.install(Options{})
	old := cclog.DataDir
	cclog.DataDir = filepath.Join(e.claude, "elsewhere")
	e.install(Options{})
	cclog.DataDir = old
	s := e.read(e.settings)
	if strings.Count(s, "autoscore") != 1 || !strings.Contains(s, "elsewhere") {
		t.Errorf("settings:\n%s", s)
	}
}

func TestTheHookCommandReadsTheSameInBashAndPowerShell(t *testing.T) {
	if got := HookCommand("C:/Users/me/.claude/claude-howlong/bin/ate.exe"); got != "C:/Users/me/.claude/claude-howlong/bin/ate.exe autoscore" {
		t.Error(got)
	}
	if got := HookCommand("C:/Users/my name/bin/ate.exe"); got != `"C:/Users/my name/bin/ate.exe" autoscore` {
		t.Error(got)
	}
	if filepath.Separator == '\\' { // backslash paths only mean something on Windows
		if got := HookCommand(`C:\Users\my name\bin\ate.exe`); got != `"C:/Users/my name/bin/ate.exe" autoscore` {
			t.Error(got)
		}
	}
	for _, c := range []string{"/home/me/.claude/claude-howlong/bin/ate autoscore", `"C:/a b/.claude/claude-howlong/bin/ate.exe" autoscore`} {
		if !ours(c) {
			t.Errorf("not recognised: %s", c)
		}
	}
	for _, c := range []string{"node other.js", "/usr/bin/ate-other autoscore"} {
		if ours(c) {
			t.Errorf("taken for ours: %s", c)
		}
	}
}

func TestADuplicateHookIsReducedToOne(t *testing.T) {
	e := setup(t)
	cmd := HookCommand(BinPath())
	e.write(e.settings, `{"hooks": {"Stop": [{"hooks": [{"type": "command", "command": `+jsonString(cmd)+`}]}, `+
		`{"hooks": [{"type": "command", "command": `+jsonString(cmd)+`}]}, {"hooks": [{"type": "command", "command": "keep.sh"}]}]}}`)
	e.install(Options{})
	s := e.read(e.settings)
	if strings.Count(s, "autoscore") != 1 || !strings.Contains(s, "keep.sh") {
		t.Errorf("settings:\n%s", s)
	}
}

func TestSettingsThatAreNotJSONAreLeftAlone(t *testing.T) {
	e := setup(t)
	e.write(e.settings, "{ not json")
	var out bytes.Buffer
	err := Install(e.self, Options{}, &out)
	if err == nil || !strings.Contains(err.Error(), "left alone") {
		t.Errorf("err %v", err)
	}
	if e.read(e.settings) != "{ not json" {
		t.Error("the file was changed")
	}
	if err := Uninstall(false, &out); err == nil {
		t.Error("uninstall edited a file it cannot read")
	}
}

func TestMissingSettingsAreCreatedAndRemovedAgain(t *testing.T) {
	e := setup(t)
	os.Remove(e.settings)
	e.install(Options{})
	if !strings.Contains(e.read(e.settings), "autoscore") {
		t.Error("no hook")
	}
	e.uninstall(false)
	if got := strings.TrimSpace(e.read(e.settings)); got != "{}" {
		t.Errorf("settings %q", got)
	}
}

func TestACRLFClaudeMDStaysCRLF(t *testing.T) {
	e := setup(t)
	e.write(e.md, "## Mine\r\n- keep me\r\n")
	e.install(Options{NoHook: true})
	got := e.read(e.md)
	if strings.Count(got, "\n") != strings.Count(got, "\r\n") {
		t.Errorf("mixed line endings: %q", got)
	}
	e.uninstall(false)
	if got := e.read(e.md); got != "## Mine\r\n- keep me\r\n" {
		t.Errorf("after uninstall %q", got)
	}
}

func TestARuleInTheMiddleIsReplacedInPlace(t *testing.T) {
	e := setup(t)
	e.write(e.md, "## A\n- a\n\n"+RuleStart+"\nold rule\n"+RuleEnd+"\n\n## B\n- b\n")
	e.install(Options{NoHook: true})
	got := e.read(e.md)
	if strings.Contains(got, "old rule") || !strings.Contains(got, "## A\n- a\n\n"+RuleStart) || !strings.HasSuffix(got, "\n\n## B\n- b\n") {
		t.Errorf("%q", got)
	}
}

func TestSyncKeepsTheAgentTextCurrentAndLeavesSettingsAlone(t *testing.T) {
	e := setup(t)
	needs, err := Sync()
	if err != nil || !needs {
		t.Fatalf("needs %v err %v: no rates yet, so they must be measured", needs, err)
	}
	e.write(filepath.Join(e.data, "rates.json"), "{}")
	if needs, _ := Sync(); needs {
		t.Error("rates exist, yet a calibration was asked for")
	}
	want, _ := Asset(agentFile)
	if e.read(filepath.Join(e.data, agentFile)) != string(want) {
		t.Error("the agent text is not in the data folder")
	}
	if e.read(e.settings) != userSettings || e.read(e.md) != userMD {
		t.Error("sync touched the user's files")
	}
	if e.exists(filepath.Join(e.claude, "agents")) {
		t.Error("sync installed the agent (the plugin provides it)")
	}
	if e.exists(BinPath()) {
		t.Error("sync copied a program (the launcher puts it there)")
	}
}

func TestEmbeddedTextIsTheWorkersInstructions(t *testing.T) {
	for _, name := range []string{agentFile, commandFile} {
		text, err := Asset(name)
		if err != nil || len(text) < 200 {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(strings.ToLower(string(text)), "python") {
			t.Errorf("%s still talks about Python", name)
		}
		if !strings.Contains(string(text), "claude-howlong") {
			t.Errorf("%s names no installed path", name)
		}
	}
}

func TestSettingsKeepTheirKeyOrderNumbersAndText(t *testing.T) {
	in := `{"z": 1.50, "a": [], "m": {"b": 2, "a": {}}, "big": 12345678901234567890, "text": "<tag> & \u00e9 \"q\"", "t": true, "n": null}`
	o, err := parseObject([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	want := "{\n  \"z\": 1.50,\n  \"a\": [],\n  \"m\": {\n    \"b\": 2,\n    \"a\": {}\n  },\n  \"big\": 12345678901234567890,\n" +
		"  \"text\": \"<tag> & é \\\"q\\\"\",\n  \"t\": true,\n  \"n\": null\n}\n"
	if got := string(o.encode()); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if _, err := parseObject([]byte(`[1]`)); err == nil {
		t.Error("an array at the top level was accepted")
	}
	if _, err := parseObject([]byte(`{} {}`)); err == nil {
		t.Error("two documents were accepted")
	}
	if o, err := parseObject([]byte("\xef\xbb\xbf{\"a\": 1}")); err != nil || len(o.keys) != 1 {
		t.Errorf("BOM: %v", err)
	}
}

func jsonString(s string) string {
	var b bytes.Buffer
	writeScalar(&b, s)
	return b.String()
}
