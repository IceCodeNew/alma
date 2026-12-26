package app

import (
	"slices"
	"testing"

	"github.com/yetone/alma/desktop-native/internal/api"
)

// Saved prompts are listed above the agent's commands, the plugins' and the
// skills, without taking Enter from a command or a skill the user typed.
func TestCmpSlashPromptsLead(t *testing.T) {
	a, ts := liveApp()
	a.cmpInit()
	ts.data.Model = "claude:opus"
	a.threads[0].Model = "claude:opus"
	a.cmp.models = []api.CmpModel{{ProviderID: "claude", ProviderType: "acp", ID: "opus", Name: "Opus"}}
	a.tk.acp = map[string]*tkACPList{"t1\x00claude": {cmds: []api.TkACPCommand{{Name: "review"}, {Name: "init"}, {Name: "pr-comments"}}}}
	a.tk.plugins = []api.TkPluginCommand{{ID: "lint.run", Title: "Lint"}, {ID: "diff", Title: "Show changes"}}
	a.cmp.skillList = []api.SKSkill{{ID: "pdf", Name: "pdf", Enabled: true}}
	a.cmp.prompts = []api.Prompt{
		{ID: "1", Name: "notes", Content: "Write the review of this pdf"},
		{ID: "2", Name: "review PR", Content: "Look at the diff"},
		{ID: "3", Name: "diff notes", Content: "What changed"},
	}

	for search, want := range map[string][]string{
		"":         {"/prompts:notes", "/prompts:review PR", "/prompts:diff notes", "/review", "/init", "/pr-comments", "/lint.run", "/diff", "/skills:pdf"},
		"rev":      {"/prompts:review PR", "/review", "/prompts:notes"},
		"review":   {"/review", "/prompts:review PR", "/prompts:notes"},
		"Review":   {"/review", "/prompts:review PR", "/prompts:notes"},
		"pd":       {"/skills:pdf", "/prompts:notes"},
		"prompts:": {"/prompts:notes", "/prompts:review PR", "/prompts:diff notes"},
		// Every prompt's label has "pr" in it: that is no match by name.
		"pr": {"/prompts:review PR", "/pr-comments", "/prompts:notes", "/prompts:diff notes"},
		// A plugin's command is typed by its ID, not by its title.
		"diff": {"/diff", "/prompts:diff notes", "/prompts:review PR"},
	} {
		var got []string
		for _, it := range a.cmpSlashRefresh("t1", "/"+search).items {
			if it.kind != cmpSlashBuiltIn {
				got = append(got, it.label)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("/%s lists %q, want %q", search, got, want)
		}
	}

	// The row picked out with the arrow keys is not carried to another query.
	a.cmpSlashRefresh("t1", "/revie").sel = 1
	if s := a.cmpSlashRefresh("t1", "/review"); s.items[s.sel].label != "/review" {
		t.Errorf("/review picks out %s, want /review", s.items[s.sel].label)
	}

	// The chat's own commands stay on top, where they were.
	if it := a.cmpSlashRefresh("t1", "/").items[0]; it.label != "/compact" {
		t.Errorf("the first row is %s, want /compact", it.label)
	}
}
