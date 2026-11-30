package migrate

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/leodnlv/vteam/internal/config"
	"github.com/leodnlv/vteam/internal/lock"
	"github.com/leodnlv/vteam/internal/schedule"
	"github.com/leodnlv/vteam/internal/session"
	"github.com/leodnlv/vteam/internal/statedir"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func project(t *testing.T) statedir.Project {
	t.Helper()
	repo := filepath.Join(t.TempDir(), "app")
	write(t, config.ConfigPath(repo), `{"baseBranch":"main","platform":"github","tasks":{"project":"app","maxRetries":3}}`)
	p, _, err := statedir.OpenIn(t.TempDir(), repo)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func writeLock(t *testing.T, dir string, pid int) {
	data, _ := json.Marshal(lock.Info{PID: pid, Timestamp: time.Now().UnixMilli(), Agent: "coder"})
	write(t, filepath.Join(dir, "info.json"), string(data))
}

func TestLegacyWithoutLegacyStateDoesNothing(t *testing.T) {
	p := project(t)
	notices, err := Legacy(p, p.Repo)
	if err != nil || notices != nil {
		t.Errorf("notices %v err %v", notices, err)
	}
	if _, err := os.Stat(p.Dir()); !os.IsNotExist(err) {
		t.Error("state directory created")
	}
}

func TestLegacyMovesTheInRepoState(t *testing.T) {
	p := project(t)
	old := filepath.Join(p.Repo, "vteam")
	write(t, filepath.Join(old, ".runs", "r1.json"), `{"runId":"r1"}`)
	write(t, filepath.Join(old, ".logs", "coder", "a.log"), "log")
	write(t, filepath.Join(old, ".memory", "coder", "facts.md"), "- fact\n")
	write(t, filepath.Join(old, ".sessions", ".gitignore"), "*\n")
	s := session.Session{RunID: "s1", Status: session.Open, LogPath: filepath.Join(old, ".logs", "coder", "a.log")}
	data, _ := json.Marshal(s)
	write(t, filepath.Join(old, ".sessions", "s1", "session.json"), string(data))
	write(t, filepath.Join(old, ".cron", "schedules.json"), `{"jobs":{"coder":{"cron":"*/5 * * * *"},"improver":{"cron":"0 * * * *"}}}`)
	write(t, filepath.Join(old, ".cron", ".gitignore"), "*\n")
	write(t, filepath.Join(p.Dir(), "schedules.json"), `{"jobs":{"coder":{"cron":"0 0 * * *"}}}`)
	writeLock(t, filepath.Join(old, ".locks", "improver.lock"), 999999)
	write(t, filepath.Join(old, ".locks", "cron.pid"), "999999")
	write(t, filepath.Join(old, "agents", "coder", "AGENT.md"), "prompt")

	notices, err := Legacy(p, p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 2 || !strings.Contains(notices[0], "moved vteam/.runs, vteam/.logs, vteam/.memory, vteam/.sessions, vteam/.cron to ") {
		t.Errorf("notices %v", notices)
	}
	for path, want := range map[string]string{
		filepath.Join(p.Dir(), "runs", "r1.json"):             `{"runId":"r1"}`,
		filepath.Join(p.Dir(), "logs", "coder", "a.log"):      "log",
		filepath.Join(p.Dir(), "memory", "coder", "facts.md"): "- fact\n",
	} {
		if got := read(t, path); got != want {
			t.Errorf("%s = %q", path, got)
		}
	}
	moved, err := session.Load(p.Dir(), "s1")
	if err != nil || moved.LogPath != filepath.Join(p.Dir(), "logs", "coder", "a.log") {
		t.Errorf("session %+v err %v", moved, err)
	}
	if _, err := os.Stat(filepath.Join(p.Dir(), "sessions", ".gitignore")); !os.IsNotExist(err) {
		t.Error("the sessions .gitignore moved along")
	}
	jobs, _ := schedule.Enabled(p.Dir())
	if diff := cmp.Diff(map[string]string{"coder": "0 0 * * *", "improver": "0 * * * *"}, jobs); diff != "" {
		t.Errorf("crons (-want +got):\n%s", diff)
	}
	entries, _ := os.ReadDir(old)
	var left []string
	for _, e := range entries {
		left = append(left, e.Name())
	}
	if diff := cmp.Diff([]string{"agents", "vteam.config.json"}, left); diff != "" {
		t.Errorf("left in vteam/ (-want +got):\n%s", diff)
	}
	if Pending(p.Repo) {
		t.Error("still pending")
	}
}

func TestLegacyLeavesFilesThatExistInTheNewPlace(t *testing.T) {
	p := project(t)
	old := filepath.Join(p.Repo, "vteam")
	write(t, filepath.Join(old, ".memory", "coder", "facts.md"), "- old\n")
	write(t, filepath.Join(old, ".memory", "coder", "store.md"), "log")
	write(t, filepath.Join(p.Dir(), "memory", "coder", "facts.md"), "- new\n")

	notices, err := Legacy(p, p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 3 || !strings.Contains(notices[1], "left 1 file(s) in vteam/") {
		t.Errorf("notices %v", notices)
	}
	if read(t, filepath.Join(p.Dir(), "memory", "coder", "facts.md")) != "- new\n" || read(t, filepath.Join(p.Dir(), "memory", "coder", "store.md")) != "log" {
		t.Error("merge went wrong")
	}
	if read(t, filepath.Join(old, ".memory", "coder", "facts.md")) != "- old\n" {
		t.Error("conflicting file not left behind")
	}
}

func TestLegacyWaitsForALiveOlderRun(t *testing.T) {
	p := project(t)
	old := filepath.Join(p.Repo, "vteam")
	write(t, filepath.Join(old, ".runs", "r1.json"), "{}")
	writeLock(t, filepath.Join(old, ".locks", "coder.lock"), os.Getpid())

	notices, err := Legacy(p, p.Repo)
	if err != nil {
		t.Fatal(err)
	}
	if len(notices) != 1 || !strings.Contains(notices[0], "running older vteam (coder, pid "+strconv.Itoa(os.Getpid())+")") {
		t.Errorf("notices %v", notices)
	}
	if _, err := os.Stat(filepath.Join(old, ".runs", "r1.json")); err != nil {
		t.Error("state moved while a run was live")
	}

	_ = os.RemoveAll(filepath.Join(old, ".locks"))
	write(t, filepath.Join(old, ".locks", "cron.pid"), strconv.Itoa(os.Getpid()))
	if notices, _ := Legacy(p, p.Repo); len(notices) != 1 || !strings.Contains(notices[0], "scheduler, pid") {
		t.Errorf("notices with a live scheduler %v", notices)
	}
}
