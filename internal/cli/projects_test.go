package cli

import (
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/leodnlv/vteam/internal/ansi"
	"github.com/leodnlv/vteam/internal/statedir"
)

func renderPlain(listed []statedir.Listed) []string {
	lines := RenderProjects(listed)
	for i, l := range lines {
		lines[i] = strings.TrimSpace(ansi.Strip(l))
	}
	return lines
}

func listed(key, repo string) statedir.Listed {
	return statedir.Listed{Project: statedir.Project{Key: key, Repo: repo, Root: "/state"}}
}

func TestRenderProjectsWithNoProjectsShowsPlaceholder(t *testing.T) {
	got := renderPlain(nil)

	if !strings.HasPrefix(got[0], "▍ Projects (0)") {
		t.Errorf("section = %q, want it to start with %q", got[0], "▍ Projects (0)")
	}
	want := "· none yet (a project registers itself on its first vteam command)"
	if diff := cmp.Diff(want, got[1]); diff != "" {
		t.Error(diff)
	}
	if len(got) != 2 {
		t.Errorf("got %d lines, want 2", len(got))
	}
}

func TestRenderProjectsListsHealthyProjectWithStateDir(t *testing.T) {
	got := renderPlain([]statedir.Listed{listed("web-app", "/src/web-app")})

	if !strings.HasPrefix(got[0], "▍ Projects (1)") {
		t.Errorf("section = %q", got[0])
	}
	want := []string{"• web-app  /src/web-app", "state /state/projects/web-app"}
	if diff := cmp.Diff(want, got[1:]); diff != "" {
		t.Error(diff)
	}
}

func TestRenderProjectsFlagsMissingRepository(t *testing.T) {
	l := listed("old", "/src/old")
	l.Missing = true

	got := renderPlain([]statedir.Listed{l})

	want := "! old  /src/old  (repository gone; 'vteam projects prune' deletes its state)"
	if diff := cmp.Diff(want, got[1]); diff != "" {
		t.Error(diff)
	}
}

func TestRenderProjectsFlagsRenamedProject(t *testing.T) {
	l := listed("app", "/src/app")
	l.RenamedTo = "app-v2"

	got := renderPlain([]statedir.Listed{l})

	want := "! app  /src/app  (now app-v2; its state moves on the next vteam command there)"
	if diff := cmp.Diff(want, got[1]); diff != "" {
		t.Error(diff)
	}
}

func TestRenderProjectsFlagsRenameClashingWithAnotherRepository(t *testing.T) {
	l := listed("app", "/src/app")
	l.RenamedTo = "shared"
	l.ClashesWith = "/src/other"

	got := renderPlain([]statedir.Listed{l})

	want := "! app  /src/app  (now shared, which /src/other already uses; give it another tasks.project)"
	if diff := cmp.Diff(want, got[1]); diff != "" {
		t.Error(diff)
	}
}

func TestRenderProjectsPrefersMissingOverRename(t *testing.T) {
	l := listed("app", "/src/app")
	l.Missing = true
	l.RenamedTo = "app-v2"

	got := renderPlain([]statedir.Listed{l})

	if !strings.Contains(got[1], "repository gone") {
		t.Errorf("line = %q, want the repository-gone note", got[1])
	}
}

func TestRenderProjectsPadsKeysToWidestKey(t *testing.T) {
	got := renderPlain([]statedir.Listed{listed("a", "/src/a"), listed("long-name", "/src/long")})

	if want := "• a          /src/a"; got[1] != want {
		t.Errorf("line = %q, want %q", got[1], want)
	}
	if want := "• long-name  /src/long"; got[3] != want {
		t.Errorf("line = %q, want %q", got[3], want)
	}
}

func TestRenderProjectsShortensHomePaths(t *testing.T) {
	t.Setenv("HOME", "/home/alice")

	got := renderPlain([]statedir.Listed{listed("app", "/home/alice/code/app")})

	if want := "• app  ~/code/app"; got[1] != want {
		t.Errorf("line = %q, want %q", got[1], want)
	}
}
