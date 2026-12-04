package run

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/leodnlv/vteam/internal/model"
	"github.com/leodnlv/vteam/internal/review"
)

// pickPRToReview returns the oldest open PR the agent's reviewFilter accepts whose head it has not reviewed yet,
// or nil when there is none. Earlier reviews are found by the marker they end with, so the platform is the record.
func (r *runner) pickPRToReview() (*model.CodeReviewContext, error) {
	open, err := r.Platform.OpenPRs(r.ctx)
	if err != nil {
		return nil, err
	}
	candidates := review.Candidates(open, r.agent.ReviewFilter)
	var failures []error
	skip := func(pr model.OpenPR, err error) error {
		if ctxErr := r.ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		r.Log.Warn(fmt.Sprintf("skipping PR #%d: %v", pr.Number, err))
		failures = append(failures, fmt.Errorf("PR #%d: %w", pr.Number, err))
		return nil
	}
	for _, pr := range candidates {
		if err := r.ctx.Err(); err != nil {
			return nil, err
		}
		bodies, err := r.Platform.ReviewBodies(r.ctx, pr.Number)
		if err != nil {
			if stop := skip(pr, err); stop != nil {
				return nil, stop
			}
			continue
		}
		reviewed := review.ReviewedSHAs(bodies, r.agent.Name)
		if slices.Contains(reviewed, strings.ToLower(pr.HeadSHA)) {
			continue
		}
		diff, err := r.Platform.PRDiff(r.ctx, pr)
		if err != nil {
			if stop := skip(pr, err); stop != nil {
				return nil, stop
			}
			continue
		}
		threads, err := r.Platform.OpenReviewThreads(r.ctx, pr.Number)
		if err != nil {
			if stop := skip(pr, err); stop != nil {
				return nil, stop
			}
			continue
		}
		cr := &model.CodeReviewContext{PR: pr, Refs: diff.Refs, Patch: diff.Patch, Threads: threads}
		picked := fmt.Sprintf("picked PR #%d by %s: %s", pr.Number, pr.Author, pr.Title)
		if n := len(reviewed); n > 0 {
			cr.PreviousSHA = reviewed[n-1]
			picked += ", re-review since " + short(cr.PreviousSHA)
		}
		r.Log.Step(picked)
		r.Log.Field("PR", pr.URL)
		r.Log.Field("head", short(diff.Refs.Head))
		return cr, nil
	}
	if len(failures) > 0 {
		return nil, fmt.Errorf("no pull request could be prepared for review: %w", errors.Join(failures...))
	}
	r.Log.Step(fmt.Sprintf("no pull requests to review (%d open, %d match the filter, all reviewed at their head)", len(open), len(candidates)))
	return nil, nil
}

// postReview posts the agent's review as one comment-only review. A comment on a line outside the diff moves to the
// nearest diff line of its file; only comments on files outside the diff go into the review body. If the platform rejects
// the review with its inline comments, it is posted again with all of them in the summary. Nothing is posted for a blocked or failed run, so the PR is picked again next run.
func (r *runner) postReview(out model.AgentOutput) error {
	cr := r.codeReview
	number := cr.PR.Number
	if out.Status == model.OutputBlocked || out.Status == model.OutputFailed {
		r.Log.Warn("no review posted, the PR is picked again next run")
		return nil
	}
	if out.Content == nil || out.Content.Type != model.ContentReview {
		r.Log.Warn("the agent returned no review, nothing posted")
		return nil
	}
	body := out.Content.Review
	diff := review.ParseDiff(cr.Patch)
	var inline []model.InlineComment
	var anchored, folded []model.ReviewLineComment
	moved := 0
	for _, c := range body.Comments {
		ic, exact, ok := diff.Place(c)
		if !ok {
			folded = append(folded, c)
			continue
		}
		text := c.Body
		if !exact {
			moved++
			text = fmt.Sprintf("**Line %d:** %s", c.Line, strings.TrimSpace(c.Body))
		}
		ic.Body = review.CommentBody(r.agent.Name, text)
		inline = append(inline, ic)
		anchored = append(anchored, c)
	}

	post := model.CodeReview{Body: review.Body(r.agent.Name, cr.Refs.Head, len(inline), folded), Comments: inline}
	failed, err := r.Platform.PostReview(r.ctx, number, cr.Refs, post)
	if err != nil && len(inline) > 0 {
		r.Log.Warn(fmt.Sprintf("the review with %d inline comments was rejected (%s), posting it with every comment in the review body", len(inline), err))
		folded, anchored, inline, failed = append(folded, anchored...), nil, nil, nil
		post = model.CodeReview{Body: review.Body(r.agent.Name, cr.Refs.Head, 0, folded)}
		_, err = r.Platform.PostReview(r.ctx, number, cr.Refs, post)
	}
	if err != nil {
		return fmt.Errorf("post the review on PR #%d: %w", number, err)
	}
	r.Log.OK(fmt.Sprintf("posted review on PR #%d (%d inline comments)", number, len(inline)-len(failed)))
	if moved > 0 {
		r.Log.Step(fmt.Sprintf("%d comments were on lines outside the diff, placed on the nearest diff line", moved))
	}
	if len(folded) > 0 {
		r.Log.Warn(fmt.Sprintf("%d comments were on files outside the diff, moved into the review body", len(folded)))
	}
	if len(failed) > 0 {
		lost := make([]model.ReviewLineComment, len(failed))
		for i, idx := range failed {
			lost[i] = anchored[idx]
		}
		r.Log.Warn(fmt.Sprintf("%d inline comments were rejected", len(failed)))
		if err := r.Platform.PostComment(r.ctx, number, review.FailedCommentsNote(r.agent.Name, lost)); err != nil {
			r.Log.Warn("failed to post them as a comment: " + err.Error())
		} else {
			r.Log.Step("posted them as a comment")
		}
	}
	r.notify("vteam "+r.agent.Name+": PR reviewed", fmt.Sprintf("#%d %s", number, cr.PR.Title))
	return nil
}

// removeEmptyParents deletes the empty directories from path's parent up to and including root. A branch name with
// slashes nests the worktree, so there can be more than one.
func removeEmptyParents(path, root string) {
	if root == "" {
		return
	}
	for dir := filepath.Dir(path); strings.HasPrefix(dir, root); dir = filepath.Dir(dir) {
		if os.Remove(dir) != nil {
			return
		}
	}
}

// misplacedComments lists the review comments that do not sit exactly on a commentable line of the diff, with the
// lines they could use, so an interactive session can be asked to fix them.
func misplacedComments(cr *model.CodeReviewContext, out model.AgentOutput) error {
	if out.Content == nil || out.Content.Type != model.ContentReview {
		return nil
	}
	diff := review.ParseDiff(cr.Patch)
	var bad []string
	for _, c := range out.Content.Review.Comments {
		if _, ok := diff.Anchor(c); !ok {
			bad = append(bad, fmt.Sprintf("%s:%d", c.Path, c.Line))
		}
	}
	if len(bad) == 0 {
		return nil
	}
	var ranges []string
	for _, f := range diff.Ranges() {
		ranges = append(ranges, fmt.Sprintf("  %s: %s", f.Path, f.Lines))
	}
	return fmt.Errorf("review comments not on a commentable line of the diff: %s. Move each to a line from this list "+
		"(on the line that causes the problem if it lies elsewhere), naming the line it is about in the comment:\n%s",
		strings.Join(bad, ", "), strings.Join(ranges, "\n"))
}
