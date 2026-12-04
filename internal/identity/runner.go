package identity

import (
	"context"
	"fmt"

	"github.com/leodnlv/vteam/internal/execx"
)

// Runner runs commands as the GitHub App: gh with its installation token, git push and ls-remote authenticated
// with it, and git commit and merge authored by its bot. Every other command runs as it would for the user.
type Runner struct {
	Inner execx.Runner
	App   *GitHubApp
}

func (r Runner) Run(ctx context.Context, c execx.Cmd) (string, error) {
	env, err := r.env(ctx, c)
	if err != nil {
		return "", fmt.Errorf("%s: act as the GitHub App: %w", c, err)
	}
	c.Env = append(append([]string(nil), c.Env...), env...)
	return r.Inner.Run(ctx, c)
}

func (r Runner) env(ctx context.Context, c execx.Cmd) ([]string, error) {
	switch c.Name {
	case "gh":
		token, err := r.App.Token(ctx)
		if err != nil {
			return nil, err
		}
		return []string{"GH_TOKEN=" + token, "GH_ENTERPRISE_TOKEN=" + token}, nil
	case "git":
		if len(c.Args) == 0 {
			return nil, nil
		}
		switch c.Args[0] {
		case "push", "ls-remote":
			return r.App.pushConfig(ctx)
		case "commit", "merge":
			bot, err := r.App.Bot(ctx)
			if err != nil {
				return nil, err
			}
			return []string{
				"GIT_AUTHOR_NAME=" + bot.Login, "GIT_AUTHOR_EMAIL=" + bot.Email,
				"GIT_COMMITTER_NAME=" + bot.Login, "GIT_COMMITTER_EMAIL=" + bot.Email,
			}, nil
		}
	}
	return nil, nil
}
