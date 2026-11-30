// Package migrate moves the state that vteam versions before the central state directory kept inside the
// repository (vteam/.runs, .logs, .memory, .sessions, .cron, .locks) into the project's state directory.
package migrate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/leodnlv/vteam/internal/lock"
	"github.com/leodnlv/vteam/internal/schedule"
	"github.com/leodnlv/vteam/internal/session"
	"github.com/leodnlv/vteam/internal/statedir"
)

// moved maps each legacy directory under vteam/ to its directory under the project state directory.
var moved = []struct{ legacy, target string }{
	{".runs", "runs"},
	{".logs", "logs"},
	{".memory", "memory"},
	{".sessions", "sessions"},
}

const (
	legacyLocks = ".locks"
	legacyCron  = ".cron"
)

func legacyDir(repo string) string { return filepath.Join(repo, "vteam") }

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// Pending reports whether repo still has state in its vteam/ directory.
func Pending(repo string) bool {
	for _, m := range moved {
		if exists(filepath.Join(legacyDir(repo), m.legacy)) {
			return true
		}
	}
	return exists(filepath.Join(legacyDir(repo), legacyLocks)) || exists(filepath.Join(legacyDir(repo), legacyCron))
}

// Legacy moves the in-repo state of p into p.Dir(), and returns notices describing what it did. Paths in
// session.json that point into vteam/.logs or vteam/.sessions are rewritten; cwd is the directory the older
// vteam ran in, which may spell the repository differently than p.Repo.
//
// It does nothing while a run of an older vteam is live (a lock in vteam/.locks or a scheduler pid), because that
// run would keep writing to the old place. A file that already exists in the new place is left behind.
func Legacy(p statedir.Project, cwd string) ([]string, error) {
	if !Pending(p.Repo) {
		return nil, nil
	}
	old := legacyDir(p.Repo)
	if busy := liveHolder(filepath.Join(old, legacyLocks)); busy != "" {
		return []string{fmt.Sprintf("vteam/ still holds state of a running older vteam (%s); it moves to %s once that finishes", busy, statedir.Short(p.Dir()))}, nil
	}
	if err := os.MkdirAll(p.Dir(), 0o755); err != nil {
		return nil, err
	}
	l, err := lock.Acquire(context.Background(), filepath.Join(p.Dir(), "migrate"), "migrate", 30*time.Second)
	if err != nil {
		return nil, err
	}
	defer l.Release()

	var movedNames []string
	left := 0
	for _, m := range moved {
		src := filepath.Join(old, m.legacy)
		if !exists(src) {
			continue
		}
		_ = os.Remove(filepath.Join(src, ".gitignore"))
		n, err := mergeMove(src, filepath.Join(p.Dir(), m.target))
		if err != nil {
			return nil, err
		}
		left += n
		movedNames = append(movedNames, "vteam/"+m.legacy)
	}
	rewriteSessions(p, []string{cwd, p.Repo})

	cron := filepath.Join(old, legacyCron)
	if exists(cron) {
		jobs, err := schedule.Enabled(cron)
		if err != nil {
			return nil, err
		}
		if _, err := schedule.Merge(p.Dir(), jobs); err != nil {
			return nil, err
		}
		if err := os.RemoveAll(cron); err != nil {
			return nil, err
		}
		movedNames = append(movedNames, "vteam/"+legacyCron)
	}
	if err := os.RemoveAll(filepath.Join(old, legacyLocks)); err != nil {
		return nil, err
	}

	notices := []string{fmt.Sprintf("moved %s to %s", strings.Join(movedNames, ", "), statedir.Short(p.Dir()))}
	if left > 0 {
		notices = append(notices, fmt.Sprintf("left %d file(s) in vteam/ that already exist in %s", left, statedir.Short(p.Dir())))
	}
	notices = append(notices, "vteam's lines in .gitignore (vteam/.locks/, .logs/, .runs/, .memory/) are no longer needed; keep .vteam-worktrees/ until it is empty")
	return notices, nil
}

// liveHolder describes the live holder of a lock in locks, or the live scheduler whose pid file is there.
func liveHolder(locks string) string {
	entries, err := os.ReadDir(locks)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if name, ok := strings.CutSuffix(e.Name(), ".lock"); ok {
			if info, live := lock.ReadLive(filepath.Join(locks, e.Name())); live {
				return fmt.Sprintf("%s, pid %d", name, info.PID)
			}
		}
	}
	if data, err := os.ReadFile(filepath.Join(locks, "cron.pid")); err == nil {
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(data))); lock.IsProcessAlive(pid) {
			return fmt.Sprintf("scheduler, pid %d", pid)
		}
	}
	return ""
}

// mergeMove moves src into dst: whole entries when dst lacks them, otherwise directory by directory. Files dst
// already has stay in src; it returns how many, and removes src when nothing is left.
func mergeMove(src, dst string) (int, error) {
	if !exists(dst) {
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return 0, err
		}
		return 0, os.Rename(src, dst)
	}
	srcInfo, err := os.Stat(src)
	if err != nil {
		return 0, err
	}
	dstInfo, err := os.Stat(dst)
	if err != nil {
		return 0, err
	}
	if !srcInfo.IsDir() || !dstInfo.IsDir() {
		return 1, nil
	}
	entries, err := os.ReadDir(src)
	if err != nil {
		return 0, err
	}
	left := 0
	for _, e := range entries {
		n, err := mergeMove(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name()))
		if err != nil {
			return left, err
		}
		left += n
	}
	if left == 0 {
		if err := os.Remove(src); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
	}
	return left, nil
}

// rewriteSessions points the log paths of the moved sessions at the new logs directory.
func rewriteSessions(p statedir.Project, repos []string) {
	for _, s := range session.List(p.Dir()) {
		changed := false
		for _, repo := range repos {
			prefix := filepath.Join(repo, "vteam", ".logs") + string(filepath.Separator)
			if rest, ok := strings.CutPrefix(s.LogPath, prefix); ok {
				s.LogPath = filepath.Join(p.Dir(), "logs", rest)
				changed = true
				break
			}
		}
		if changed {
			_ = session.Save(p.Dir(), s)
		}
	}
}
