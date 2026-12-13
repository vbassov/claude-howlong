package install

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The plugin files at the repository root: valid JSON, consistent names, every path they point to exists.
// (`claude plugin validate .` is the full check; this keeps CI honest without Claude Code.)

var root = filepath.Join("..", "..", "..")

func load(t *testing.T, rel string, into any) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, into); err != nil {
		t.Fatalf("%s: %v", rel, err)
	}
}

func file(t *testing.T, rel string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestManifestAndMarketplaceAgree(t *testing.T) {
	var plugin struct {
		Name   string `json:"name"`
		Author struct {
			Name string `json:"name"`
		} `json:"author"`
	}
	var market struct {
		Owner struct {
			Name string `json:"name"`
		} `json:"owner"`
		Plugins []map[string]any `json:"plugins"`
	}
	load(t, ".claude-plugin/plugin.json", &plugin)
	load(t, ".claude-plugin/marketplace.json", &market)
	if !regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`).MatchString(plugin.Name) {
		t.Errorf("name %q", plugin.Name)
	}
	entry := market.Plugins[0]
	if entry["name"] != plugin.Name || entry["source"] != "./" {
		t.Errorf("marketplace entry %v", entry)
	}
	if market.Owner.Name != plugin.Author.Name {
		t.Error("owner and author differ")
	}
	if _, has := entry["version"]; has {
		t.Error("plugin.json owns the version")
	}
}

func TestHooksPointAtFilesThatExistAndFollowTheDirectoryRules(t *testing.T) {
	var cfg struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
				Async   bool   `json:"async"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	load(t, "hooks/hooks.json", &cfg)
	if len(cfg.Hooks) != 2 || cfg.Hooks["SessionStart"] == nil || cfg.Hooks["Stop"] == nil {
		t.Fatalf("events %v", cfg.Hooks)
	}
	path := regexp.MustCompile(`\$\{CLAUDE_PLUGIN_ROOT\}/([\w./-]+)`)
	// Anthropic's directory blocks a hook command with any variable but ${CLAUDE_PLUGIN_ROOT}, a command
	// substitution, a wildcard or an inline program, and wants every path written from ${CLAUDE_PLUGIN_ROOT}.
	forbidden := regexp.MustCompile("[$`*?]|\\s-c\\s|(^|\\W)/")
	for event, groups := range cfg.Hooks {
		for _, g := range groups {
			for _, h := range g.Hooks {
				// The only hook that may block prints the rule: its text reaches Claude only when the hook runs
				// before the first prompt, and a plain echo ends at once.
				if !h.Async && !strings.HasPrefix(h.Command, "echo ") {
					t.Errorf("%s: the plugin's hooks must never block Claude Code", event)
				}
				for _, m := range path.FindAllStringSubmatch(h.Command, -1) {
					if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(m[1]))); err != nil {
						t.Errorf("%s: %s does not exist", event, m[1])
					}
				}
				bare := strings.ReplaceAll(h.Command, "${CLAUDE_PLUGIN_ROOT}", "ROOT")
				if forbidden.MatchString(bare) {
					t.Errorf("%s: %s", event, h.Command)
				}
			}
		}
	}
}

func TestSessionStartPrintsTheRuleThatNamesTheAgentAndTheSkill(t *testing.T) {
	var cfg struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
				Async   bool   `json:"async"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	load(t, "hooks/hooks.json", &cfg)
	var rule string
	for _, g := range cfg.Hooks["SessionStart"] {
		for _, h := range g.Hooks {
			if strings.HasPrefix(h.Command, "echo ") {
				if h.Async {
					t.Error("the rule must print before the first prompt: the hook cannot be async")
				}
				rule = h.Command
			}
		}
	}
	if rule == "" {
		t.Fatal("no SessionStart hook prints the rule")
	}
	for _, want := range []string{"Never state how long", "howlong:time-estimator", "howlong:estimate-here"} {
		if !strings.Contains(rule, want) {
			t.Errorf("the rule lacks %q", want)
		}
	}
	// the names it gives must be the real ones: the agent file and the command file
	if !strings.Contains(file(t, "agents/time-estimator.md"), "name: time-estimator") {
		t.Error("the agent is not called time-estimator")
	}
	if file(t, "commands/estimate-here.md") == "" {
		t.Error("the command file is empty")
	}
	// a plain echo must read the same in sh and in PowerShell: no quotes inside, no special characters
	text := strings.TrimSuffix(strings.TrimPrefix(rule, `echo "`), `"`)
	if strings.ContainsAny(text, "\"'`$!&|<>;()") {
		t.Errorf("the rule text has characters that differ between shells: %s", text)
	}
}

func TestAgentAndCommandLiveWhereThePluginLoadsThemAndMatchTheEmbeddedCopies(t *testing.T) {
	for rel, name := range map[string]string{"agents/time-estimator.md": agentFile, "commands/estimate-here.md": commandFile} {
		want, err := Asset(name)
		if err != nil {
			t.Fatal(err)
		}
		if file(t, rel) != string(want) {
			t.Errorf("%s differs from go/internal/install/assets/%s: copy the plugin file over it", rel, name)
		}
	}
	if !strings.Contains(file(t, "commands/estimate-here.md"), "~/.claude/claude-howlong/time-estimator.md") {
		t.Error("the command does not read the agent text from the data folder")
	}
}

func TestTheAgentOnlyNamesCommandsTheProgramHas(t *testing.T) {
	agent := file(t, "agents/time-estimator.md")
	for _, sub := range regexp.MustCompile("`ate ([a-z]+)").FindAllStringSubmatch(agent, -1) {
		switch sub[1] {
		case "estimate", "calibrate", "compare", "history":
		default:
			t.Errorf("the agent calls `ate %s`", sub[1])
		}
	}
	if !strings.Contains(agent, "ate estimate - <<'EOF'") {
		t.Error("the estimate call is gone")
	}
}

func TestLaunchersAgreeOnTheRepository(t *testing.T) {
	re := regexp.MustCompile(`(?m)\$?Repo\s*=\s*'([^']+)'|^REPO="([^"]+)"`)
	repo := func(text string) string {
		m := re.FindStringSubmatch(text)
		if m == nil {
			return ""
		}
		return m[1] + m[2]
	}
	sh, ps := repo(file(t, "bin/ate")), repo(file(t, "bin/ate.ps1"))
	if sh == "" || sh != ps {
		t.Errorf("sh launcher %q, PowerShell launcher %q", sh, ps)
	}
}

func TestIconIsASquarePNGOfAtLeast512(t *testing.T) {
	head := file(t, ".claude-plugin/icon.png")[:24]
	if head[:8] != "\x89PNG\r\n\x1a\n" {
		t.Fatal("not a PNG")
	}
	w := int(head[16])<<24 | int(head[17])<<16 | int(head[18])<<8 | int(head[19])
	h := int(head[20])<<24 | int(head[21])<<16 | int(head[22])<<8 | int(head[23])
	if w != h || w < 512 {
		t.Errorf("%dx%d", w, h)
	}
}
