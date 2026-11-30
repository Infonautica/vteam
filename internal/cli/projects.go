package cli

import (
	"fmt"
	"io"
	"strings"

	"github.com/leodnlv/vteam/internal/ansi"
	"github.com/leodnlv/vteam/internal/log"
	"github.com/leodnlv/vteam/internal/statedir"
	"github.com/spf13/cobra"
)

func projectsCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "projects",
		Short: "List the vteam projects on this machine and where their state lives",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := statedir.Root()
			if err != nil {
				return err
			}
			listed, err := statedir.List(root)
			if err != nil {
				return err
			}
			lines := append([]string{log.FormatBanner("projects", "state: "+statedir.Short(root))}, RenderProjects(listed)...)
			fmt.Fprintln(cmd.OutOrStdout(), strings.Join(lines, "\n")+"\n")
			return nil
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "prune",
		Short: "Forget projects whose repository is gone and delete their state",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := statedir.Root()
			if err != nil {
				return err
			}
			pruned, err := statedir.Prune(root)
			printPruned(cmd.OutOrStdout(), root, pruned)
			return err
		},
	})
	return cmd
}

// RenderProjects renders the Projects section of vteam projects.
func RenderProjects(listed []statedir.Listed) []string {
	lines := []string{log.FormatSection(fmt.Sprintf("Projects (%d)", len(listed)))}
	if len(listed) == 0 {
		return append(lines, log.FormatListItem(ansi.Muted("·"), ansi.Dim("none yet (a project registers itself on its first vteam command)")))
	}
	width := 0
	for _, l := range listed {
		width = max(width, len(l.Key))
	}
	for _, l := range listed {
		name := ansi.Bold(log.PadEnd(l.Key, width)) + "  " + statedir.Short(l.Repo)
		switch {
		case l.Missing:
			lines = append(lines, log.FormatListItem(ansi.Warn("!"), name+"  "+ansi.Muted("(repository gone; 'vteam projects prune' deletes its state)")))
		case l.ClashesWith != "":
			lines = append(lines, log.FormatListItem(ansi.Warn("!"), name+"  "+ansi.Muted(fmt.Sprintf("(now %s, which %s already uses; give it another tasks.project)", l.RenamedTo, statedir.Short(l.ClashesWith)))))
		case l.RenamedTo != "":
			lines = append(lines, log.FormatListItem(ansi.Warn("!"), name+"  "+ansi.Muted(fmt.Sprintf("(now %s; its state moves on the next vteam command there)", l.RenamedTo))))
		default:
			lines = append(lines, log.FormatListItem(ansi.Info("•"), name))
		}
		lines = append(lines, log.FormatListDetail("state", statedir.Short(l.Dir())))
	}
	return lines
}

func printPruned(out io.Writer, root string, pruned []statedir.Project) {
	lines := []string{log.FormatBanner("projects prune", "state: "+statedir.Short(root)), log.FormatSection("Pruned")}
	if len(pruned) == 0 {
		lines = append(lines, log.FormatListItem(ansi.Muted("·"), ansi.Dim("nothing to prune")))
	}
	for _, p := range pruned {
		lines = append(lines, log.FormatListItem(ansi.OK("✓"), ansi.Bold(p.Key)+"  "+statedir.Short(p.Repo)))
		lines = append(lines, log.FormatListDetail("deleted", statedir.Short(p.Dir())))
	}
	fmt.Fprintln(out, strings.Join(lines, "\n")+"\n")
}
