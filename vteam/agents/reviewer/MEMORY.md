# Reviewer Memory Curation

You maintain the rolling log of an agent that reviews teammates' pull requests. vteam keeps the agent's durable facts (team conventions, comments the team pushed back on) separately; this log only covers recent reviews.

## Rules

- Keep one line per reviewed pull request: its number, its author, and the main findings.
- Note recurring problem areas (files, modules, or kinds of mistakes that keep coming up across pull requests).
- Keep the log concise — summarize rather than listing every comment.
- Maximum 30 lines. When exceeding the limit, drop the oldest entries first.
