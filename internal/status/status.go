// Package status renders vteam status: running agents, the scheduler, next picks, and tasks that need attention.
package status

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leodnlv/vteam/internal/ansi"
	"github.com/leodnlv/vteam/internal/config"
	"github.com/leodnlv/vteam/internal/log"
	"github.com/leodnlv/vteam/internal/memory"
	"github.com/leodnlv/vteam/internal/model"
	"github.com/leodnlv/vteam/internal/runstate"
	"github.com/leodnlv/vteam/internal/schedule"
	"github.com/leodnlv/vteam/internal/session"
	"github.com/leodnlv/vteam/internal/statedir"
	"github.com/leodnlv/vteam/internal/tasks"
	"golang.org/x/sync/errgroup"
)

type Deps struct {
	Cwd     string
	Project statedir.Project
	Config  *config.Config
	Tasks   tasks.Manager
	Now     func() time.Time
	Host    string
	IsAlive func(pid int) bool
	// Orphans lists worktrees under worktreeDir (absolute) that no path in inUse refers to.
	Orphans func(ctx context.Context, repoRoot, worktreeDir string, inUse []string) ([]string, error)
	// Pipeline is the window of the pipeline sections (tasks created, activity, lead time)
	// added after the rest; zero leaves them out.
	Pipeline time.Duration
	// heading prefixes every section title; set by RenderAll to the project name.
	heading string
}

func (d Deps) section(title string) string {
	if d.heading != "" {
		title = d.heading + " · " + title
	}
	return log.FormatSection(title)
}

type runningJob struct {
	runstate.LiveRun
	task *model.Task
}

type loadedAgents struct {
	agents []*config.Agent
	errors []string
}

func Render(ctx context.Context, d Deps) ([]string, error) {
	banner := log.FormatBanner("status", fmt.Sprintf("aven: %s · label: %s", d.Config.Tasks.Project, d.Config.Tasks.Label))
	body, err := render(ctx, d, schedule.RenderScheduler(d.Project.Root, &d.Project, d.Now()))
	if err != nil {
		return nil, err
	}
	return append([]string{banner}, body...), nil
}

// Project is one registered project for RenderAll. Err is why its Deps could not be built (e.g. a broken config).
type Project struct {
	Name string
	Deps Deps
	Err  error
}

// RenderAll renders vteam status --all: the scheduler with every project's crons, then each project's sections
// with the project name in their titles.
func RenderAll(ctx context.Context, root string, projects []Project, now time.Time) []string {
	lines := []string{log.FormatBanner("status", fmt.Sprintf("%d projects", len(projects)))}
	lines = append(lines, schedule.RenderScheduler(root, nil, now)...)
	if len(projects) == 0 {
		lines = append(lines, log.FormatSection("Projects"))
		return append(lines, log.FormatListItem(ansi.Muted("·"), ansi.Dim("no projects (run a vteam command in one to register it)")))
	}
	for _, p := range projects {
		err := p.Err
		if err == nil {
			p.Deps.heading = p.Name
			var body []string
			if body, err = render(ctx, p.Deps, nil); err == nil {
				lines = append(lines, body...)
				continue
			}
		}
		lines = append(lines, log.FormatSection(p.Name), log.FormatListItem(ansi.Fail("✗"), err.Error()))
	}
	return lines
}

// render renders the sections of one project, with scheduler placed after the running jobs and sessions.
func render(ctx context.Context, d Deps, scheduler []string) ([]string, error) {
	var idx tasks.Index
	var ready []model.Task
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() (err error) { idx, err = d.Tasks.GetIndex(gctx); return })
	g.Go(func() (err error) { ready, err = d.Tasks.ListReady(gctx); return })
	if err := g.Wait(); err != nil {
		return nil, err
	}
	loaded := loadAgents(d.Cwd)
	running := findRunningJobs(d, idx)
	now := d.Now()

	lines := renderRunning(d, running, now)
	lines = append(lines, renderSessions(d, now)...)
	lines = append(lines, scheduler...)
	lines = append(lines, renderUpNext(d, loaded.agents, ready)...)
	lines = append(lines, renderAwaitingMerge(d, idx)...)
	lines = append(lines, renderWaitingOnYou(ctx, d, loaded, idx, running, now)...)
	if d.Pipeline > 0 {
		data := pipelineData{tasks: idx.All, runs: runstate.List(d.Project.Dir()), sessions: session.List(d.Project.Dir())}
		lines = append(lines, renderPipeline(data, d.Pipeline, now)...)
	}
	return lines, nil
}

func loadAgents(cwd string) loadedAgents {
	var l loadedAgents
	for _, name := range config.ListAgentNames(cwd) {
		agent, err := config.ResolveAgent(name, cwd)
		if err != nil {
			l.errors = append(l.errors, fmt.Sprintf("agent %q failed to load: %s", name, err))
			continue
		}
		l.agents = append(l.agents, agent)
	}
	return l
}

func findRunningJobs(d Deps, idx tasks.Index) []runningJob {
	var jobs []runningJob
	for _, run := range runstate.FindLive(d.Project.Dir()) {
		job := runningJob{LiveRun: run}
		for _, t := range idx.ByStatus[model.StatusActive] {
			if t.Metadata[model.MetaClaimedHost] == d.Host && t.Metadata[model.MetaClaimedPID] == strconv.Itoa(run.Lock.PID) {
				job.task = &t
				break
			}
		}
		jobs = append(jobs, job)
	}
	return jobs
}

func renderRunning(d Deps, running []runningJob, now time.Time) []string {
	lines := []string{d.section("Running")}
	if len(running) == 0 {
		return append(lines, log.FormatListItem(ansi.Muted("·"), ansi.Dim("nothing running")))
	}
	width := 0
	for _, r := range running {
		width = max(width, len(r.Name))
	}
	for _, job := range running {
		meta := ansi.Muted(fmt.Sprintf("pid %d · %s", job.Lock.PID, log.FormatAge(now.Sub(job.Lock.Time()))))
		task := ""
		if job.task != nil {
			task = "  " + formatTask(*job.task)
		}
		lines = append(lines, log.FormatListItem(ansi.Live("●"), ansi.Bold(log.PadEnd(job.Name, width))+"  "+meta+task))
		if job.State != nil && job.State.WorktreePath != "" {
			lines = append(lines, log.FormatListDetail("worktree", statedir.Short(job.State.WorktreePath)))
		}
	}
	return lines
}

// renderSessions lists open interactive sessions, and abandoned ones whose worktree is still there to clean up.
func renderSessions(d Deps, now time.Time) []string {
	var lines []string
	for _, s := range session.List(d.Project.Dir()) {
		age := ""
		if started, err := time.Parse(time.RFC3339Nano, s.StartedAt); err == nil {
			age = " · " + log.FormatAge(now.Sub(started))
		}
		task := ""
		if s.Task != nil {
			task = "  " + formatTask(*s.Task)
		}
		switch s.Status {
		case session.Open, session.Submitting:
			lines = append(lines, log.FormatListItem(ansi.Live("◆"), ansi.Bold(s.Agent)+"  "+ansi.Muted(s.Handle+age)+task))
			lines = append(lines, log.FormatListDetail("worktree", statedir.Short(s.WorktreePath)))
		case session.Abandoned:
			if _, err := os.Stat(s.WorktreePath); err != nil {
				continue
			}
			lines = append(lines, log.FormatListItem(ansi.Warn("!"), ansi.Bold(s.Agent)+"  "+ansi.Muted(s.Handle+" · abandoned"+age)+task))
			lines = append(lines, log.FormatListDetail("worktree", statedir.Short(s.WorktreePath)+" "+ansi.Muted("(workmux remove "+s.Handle+")")))
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return append([]string{d.section("Interactive sessions")}, lines...)
}

func renderUpNext(d Deps, agents []*config.Agent, ready []model.Task) []string {
	var pickers []*config.Agent
	width := 0
	for _, a := range agents {
		if a.Input != "" {
			pickers = append(pickers, a)
			width = max(width, len(a.Name))
		}
	}
	if len(pickers) == 0 {
		return nil
	}
	lines := []string{d.section("Up next")}
	for _, a := range pickers {
		lines = append(lines, log.FormatListItem(ansi.Info("•"), ansi.Bold(log.PadEnd(a.Name, width))+"  "+describeNextPick(a, ready, d.Config)))
	}
	return lines
}

func describeNextPick(a *config.Agent, ready []model.Task, cfg *config.Config) string {
	if a.Input == config.InputPR {
		if a.PRTriggerLabel != "" {
			return fmt.Sprintf("open PRs labelled %q", a.PRTriggerLabel)
		}
		return "any open PR with review feedback"
	}
	task, ok := tasks.PickNext(ready, a.TaskFilter, cfg.Tasks.MaxRetries)
	if !ok {
		return ansi.Dim("nothing ready")
	}
	followUp := ""
	if a.Worktree && task.Metadata[model.MetaPRURL] != "" {
		followUp = ansi.Muted(" (PR follow-up)")
	}
	return formatTask(task) + followUp
}

func renderAwaitingMerge(d Deps, idx tasks.Index) []string {
	var awaiting []model.Task
	for _, t := range idx.ByStatus[model.StatusDone] {
		if t.Metadata[model.MetaPRURL] != "" && t.Metadata[model.MetaMerged] != "true" {
			awaiting = append(awaiting, t)
		}
	}
	if len(awaiting) == 0 {
		return nil
	}
	lines := []string{d.section(fmt.Sprintf("Awaiting merge (%d)", len(awaiting)))}
	for _, t := range awaiting {
		lines = append(lines, log.FormatListItem(ansi.Info("•"), ansi.Bold(t.Ref)+" "+t.Title+"  "+ansi.Muted(t.Metadata[model.MetaPRURL])))
	}
	return lines
}

// renderWaitingOnYou lists what needs a human: things that are broken first, then the oldest tasks to triage
// and PRs to review.
func renderWaitingOnYou(ctx context.Context, d Deps, loaded loadedAgents, idx tasks.Index, running []runningJob, now time.Time) []string {
	var items []string
	warning := func(text string) { items = append(items, log.FormatListItem(ansi.Warn("!"), text)) }
	failure := func(text string) { items = append(items, log.FormatListItem(ansi.Fail("✗"), text)) }

	for _, e := range loaded.errors {
		failure(e)
	}
	var taskAgents []*config.Agent
	for _, a := range loaded.agents {
		if a.Input == config.InputTask {
			taskAgents = append(taskAgents, a)
		}
	}
	for _, t := range idx.ByStatus[model.StatusTodo] {
		ref := ansi.Bold(t.Ref)
		routed := false
		for _, a := range taskAgents {
			if tasks.MatchesFilter(t, a.TaskFilter) {
				routed = true
				break
			}
		}
		switch {
		case !routed:
			failure(ref + " matches no agent's taskFilter and will never be picked")
		case t.RetryCount >= d.Config.Tasks.MaxRetries:
			failure(fmt.Sprintf("%s hit max retries (%d/%d) and will not be picked", ref, t.RetryCount, d.Config.Tasks.MaxRetries))
		}
	}

	for _, t := range idx.ByStatus[model.StatusActive] {
		ref := ansi.Bold(t.Ref)
		pid := tasks.ClaimedPID(t)
		switch {
		case tasks.HeldBySession(t):
		case pid == 0:
			warning(ref + " is active without a vteam claim " + ansi.Muted("(reset it by hand if it is stuck)"))
		case t.Metadata[model.MetaClaimedHost] == d.Host && !d.IsAlive(pid):
			failure(fmt.Sprintf("%s is active but its process (pid %d) is dead %s", ref, pid, ansi.Muted("(run 'vteam clean')")))
		}
	}

	inUse := session.WorktreePaths(d.Project.Dir())
	for _, r := range running {
		if r.State != nil && r.State.WorktreePath != "" {
			inUse = append(inUse, r.State.WorktreePath)
		}
	}
	var leftovers []string
	for _, dir := range statedir.WorktreeDirs(d.Project.Dir(), d.Cwd) {
		if found, err := d.Orphans(ctx, d.Cwd, dir, inUse); err == nil {
			leftovers = append(leftovers, found...)
		}
	}
	if len(leftovers) > 0 {
		lines := []string{fmt.Sprintf("%d worktree(s) with no running agent %s", len(leftovers), ansi.Muted("(run 'vteam clean')"))}
		for _, p := range leftovers {
			lines = append(lines, ansi.Muted(statedir.Short(p)))
		}
		warning(strings.Join(lines, "\n"))
	}

	for _, a := range loaded.agents {
		if a.Memory == nil {
			continue
		}
		if n := memory.CountFacts(d.Project.Dir(), a.Name); n > memory.FactsWarnLines {
			path := statedir.Short(memory.FactsPath(d.Project.Dir(), a.Name))
			warning(fmt.Sprintf("%s has %d memory facts %s", ansi.Bold(a.Name), n, ansi.Muted("(prune "+path+")")))
		}
	}

	items = append(items, renderWaitingTasks(idx.All, now)...)
	if len(items) == 0 {
		return nil
	}
	return append([]string{d.section("Waiting on you")}, items...)
}

const waitingLimit = 5

type waitingTask struct {
	kind string
	age  time.Duration
	task model.Task
}

// renderWaitingTasks lists the oldest inbox tasks (to triage) and open PRs (to review), flagging those older than a day.
func renderWaitingTasks(all []model.Task, now time.Time) []string {
	var waiting []waitingTask
	for _, t := range all {
		switch stageOf(t) {
		case stageInbox:
			if at, ok := parseTime(t.CreatedAt); ok {
				waiting = append(waiting, waitingTask{"triage", now.Sub(at), t})
			}
		case stagePROpen:
			if at, ok := firstPR(t); ok {
				waiting = append(waiting, waitingTask{"review", now.Sub(at), t})
			}
		}
	}
	slices.SortFunc(waiting, func(a, b waitingTask) int { return cmp.Compare(b.age, a.age) })
	var lines []string
	for _, w := range waiting[:min(len(waiting), waitingLimit)] {
		glyph := ansi.Info("•")
		if w.age > 24*time.Hour {
			glyph = ansi.Warn("!")
		}
		text := log.PadEnd(w.kind, 8) + log.PadEnd(log.FormatAge(w.age), 9) + formatTask(w.task) + "  " + ansi.Muted(origin(w.task))
		lines = append(lines, log.FormatListItem(glyph, text))
	}
	if more := len(waiting) - waitingLimit; more > 0 {
		lines = append(lines, log.FormatListItem(ansi.Muted("·"), ansi.Dim(fmt.Sprintf("and %d more", more))))
	}
	return lines
}

var severityColor = map[model.Severity]func(string) string{
	model.SeverityCritical: func(s string) string { return ansi.Bold(ansi.Fail(s)) },
	model.SeverityHigh:     ansi.Fail,
	model.SeverityMedium:   ansi.Warn,
	model.SeverityLow:      ansi.Muted,
}

func formatTask(t model.Task) string {
	paint, ok := severityColor[t.Severity]
	if !ok {
		paint = ansi.Muted
	}
	return ansi.Bold(t.Ref) + " " + paint("["+string(t.Severity)+"]") + " " + t.Title
}
