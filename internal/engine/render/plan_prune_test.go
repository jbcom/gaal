package render

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func prunePlan() *PlanReport {
	return &PlanReport{
		Prune: []PlanPruneEntry{
			{Kind: "skill", Target: "/w/repo-a/.claude/skills", Name: "orphan", Action: PlanDelete},
			{Kind: "mcp", Target: "/w/repo-a/.mcp.json", Name: "stale-server", Action: PlanDelete},
		},
		PruneSkipped: []PlanPruneSkip{
			{Kind: "skill", Target: "/w/repo-b/.claude/skills", Reason: "source owner/x is not cached yet"},
		},
		HasChanges: true,
	}
}

func TestPlanRenderers_ListPruneEntriesAndSkips(t *testing.T) {
	tests := []struct {
		name   string
		format OutputFormat
		want   []string
	}{
		{"verbose", FormatVerbose, []string{"prune", "orphan", "stale-server", "/w/repo-a/.claude/skills", "skipped", "owner/x is not cached yet", "gaal sync --prune"}},
		{"table", FormatTable, []string{"Prune", "orphan", "stale-server", "delete", "owner/x is not cached yet"}},
		{"summary", FormatText, []string{"orphan", "stale-server", "skipped", "gaal sync --prune"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			renderer, err := NewPlanRenderer(tt.format)
			if err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			if err := renderer.Render(&buf, prunePlan()); err != nil {
				t.Fatalf("Render: %v", err)
			}
			out := buf.String()
			if strings.Contains(out, "nothing to do") {
				t.Errorf("a plan with prune entries is not empty:\n%s", out)
			}
			for _, want := range tt.want {
				if !strings.Contains(out, want) {
					t.Errorf("%s plan lacks %q:\n%s", tt.name, want, out)
				}
			}
		})
	}
}

func TestPlanJSON_CarriesPruneSections(t *testing.T) {
	renderer, err := NewPlanRenderer(FormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := renderer.Render(&buf, prunePlan()); err != nil {
		t.Fatal(err)
	}
	var got PlanReport
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, buf.String())
	}
	if len(got.Prune) != 2 || got.Prune[0].Action != PlanDelete || len(got.PruneSkipped) != 1 {
		t.Errorf("prune sections lost in JSON: %+v", got)
	}
}

func TestPlanRenderers_OmitPruneWhenAbsent(t *testing.T) {
	for _, format := range []OutputFormat{FormatText, FormatVerbose, FormatTable} {
		renderer, err := NewPlanRenderer(format)
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if err := renderer.Render(&buf, &PlanReport{HasChanges: true, Repositories: []PlanRepoEntry{{Path: "src/a", Type: "git", Action: PlanClone}}}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(buf.String()), "prune") {
			t.Errorf("%s plan mentions prune without any prune data:\n%s", format, buf.String())
		}
	}
}
