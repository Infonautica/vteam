// Package memory stores an agent's memory under <project state>/memory/<agent>/: durable facts that only the orchestrator
// appends to (facts.md) and a rolling log that the curation agent rewrites after each run (store.md).
package memory

import (
	"os"
	"path/filepath"
	"strings"
)

// FactsWarnLines is the facts.md size above which vteam status asks a human to prune it.
const FactsWarnLines = 50

func Dir(state, agent string) string {
	return filepath.Join(state, "memory", agent)
}

func LogPath(state, agent string) string {
	return filepath.Join(Dir(state, agent), "store.md")
}

func FactsPath(state, agent string) string {
	return filepath.Join(Dir(state, agent), "facts.md")
}

func read(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func ReadLog(state, agent string) string { return read(LogPath(state, agent)) }

func ReadFacts(state, agent string) string { return read(FactsPath(state, agent)) }

func WriteLog(state, agent, content string) error {
	return write(LogPath(state, agent), strings.TrimSpace(content)+"\n")
}

func write(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// CountFacts is the number of non-blank lines in facts.md.
func CountFacts(state, agent string) int {
	n := 0
	for line := range strings.Lines(ReadFacts(state, agent)) {
		if strings.TrimSpace(line) != "" {
			n++
		}
	}
	return n
}

func normalizeFact(fact string) string {
	fact = strings.Join(strings.Fields(fact), " ")
	return strings.TrimSpace(strings.TrimPrefix(fact, "- "))
}

// AppendFacts adds each fact to facts.md as a "- " line, skipping blank ones and ones already in the file, and
// returns how many it added. Facts are never removed by vteam; humans prune the file.
func AppendFacts(state, agent string, facts []string) (int, error) {
	current := ReadFacts(state, agent)
	known := map[string]bool{}
	for line := range strings.Lines(current) {
		known[normalizeFact(line)] = true
	}
	var added []string
	for _, f := range facts {
		f = normalizeFact(f)
		if f == "" || known[f] {
			continue
		}
		known[f] = true
		added = append(added, "- "+f)
	}
	if len(added) == 0 {
		return 0, nil
	}
	content := strings.Join(added, "\n") + "\n"
	if current != "" {
		content = current + "\n" + content
	}
	return len(added), write(FactsPath(state, agent), content)
}
