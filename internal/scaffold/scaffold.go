// Package scaffold implements vteam init: it writes the default agents and config into a project.
package scaffold

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/leodnlv/vteam/internal/ansi"
	"github.com/leodnlv/vteam/internal/config"
	"github.com/leodnlv/vteam/internal/log"
)

//go:embed templates
var templates embed.FS

var DefaultAgents = []string{"improver", "security-analyst", "coder", "test-writer", "reviewer"}

var ErrExists = errors.New("vteam/ directory already exists. Aborting")

func Template(name string) ([]byte, error) {
	return templates.ReadFile("templates/" + name)
}

func copyTemplate(name, dest string) error {
	data, err := Template(name)
	if err != nil {
		return err
	}
	return os.WriteFile(dest, data, 0o644)
}

func indentJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(v)
	return buf.Bytes(), err
}

type Result struct {
	Project string
	Label   string
}

func Init(cwd string) (Result, error) {
	vteamDir := filepath.Join(cwd, "vteam")
	if _, err := os.Stat(vteamDir); err == nil {
		return Result{}, ErrExists
	}

	for _, agent := range DefaultAgents {
		dir := filepath.Join(vteamDir, "agents", agent)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return Result{}, err
		}
		for src, dest := range map[string]string{".agent.json": "agent.json", ".agent.md": "AGENT.md", ".memory.md": "MEMORY.md"} {
			if err := copyTemplate(agent+src, filepath.Join(dir, dest)); err != nil {
				return Result{}, err
			}
		}
	}
	if err := os.WriteFile(filepath.Join(vteamDir, "agent.schema.json"), config.AgentSchemaJSON, 0o644); err != nil {
		return Result{}, err
	}

	raw, err := Template("vteam.config.json")
	if err != nil {
		return Result{}, err
	}
	var cfg map[string]any
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Result{}, err
	}
	tasks := cfg["tasks"].(map[string]any)
	project := filepath.Base(cwd)
	tasks["project"] = project
	data, err := indentJSON(cfg)
	if err != nil {
		return Result{}, err
	}
	if err := os.WriteFile(config.ConfigPath(cwd), data, 0o644); err != nil {
		return Result{}, err
	}
	label, _ := tasks["label"].(string)
	return Result{Project: project, Label: label}, nil
}

func Render(res Result, stateDir string) []string {
	type entry struct{ path, detail string }
	entries := []entry{{"vteam/vteam.config.json", "aven project: " + res.Project}}
	for _, agent := range DefaultAgents {
		entries = append(entries, entry{"vteam/agents/" + agent + "/", "agent.json · AGENT.md · MEMORY.md"})
	}
	entries = append(entries, entry{"vteam/agent.schema.json", "editor autocomplete for agent.json"})
	width := 0
	for _, e := range entries {
		width = max(width, len(e.path))
	}

	lines := []string{log.FormatBanner("init", "aven: "+res.Project+" · label: "+res.Label), log.FormatSection("Created")}
	for _, e := range entries {
		lines = append(lines, log.FormatListItem(ansi.OK("✓"), ansi.Bold(log.PadEnd(e.path, width))+"  "+ansi.Muted(e.detail)))
	}
	lines = append(lines,
		log.FormatSection("State"),
		log.FormatListItem(ansi.Info("•"), ansi.Bold(stateDir)),
		log.FormatListDetail("holds", "logs, memory, run state, and worktrees, outside the repo "+ansi.Muted("('vteam projects' lists every project)")),
		log.FormatSection("Next steps"),
		log.FormatListItem(ansi.Info("1"), "tune the agents in "+ansi.Bold("vteam/agents/<name>/")+ansi.Muted("  (agent.json, AGENT.md, MEMORY.md)")),
		log.FormatListItem(ansi.Info("2"), "run "+ansi.Bold("'vteam'")+" to open the TUI, start the improver, and enable crons"),
		log.FormatListItem(ansi.Info("3"), "triage its findings in aven: move the ones worth fixing from inbox to todo"),
	)
	return lines
}
