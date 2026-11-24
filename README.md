# csess

Search recent Claude Code sessions across profiles (`~/.claude-work`, `~/.claude-personal`, …), preview what each one was about, and resume it with the right `CLAUDE_CONFIG_DIR` and working directory.

Data comes straight from the session `.jsonl` files: the AI title (or `/rename` title), cwd, branch, every prompt, and the last reply. No LLM calls.

## Build

    go build -o csess .

## Use

    csess                       # work + personal, last 14 days
    csess -days 0               # all history
    csess -profiles default,work,personal
    csess -profiles work,lab=~/.claude-lab
    csess -all                  # include claude-mem observer sessions
    csess -print                # print the resume command instead of running it

| Key | Action |
| --- | --- |
| type | filter (all words must match title, prompts, dir, branch, profile, or id) |
| ↑ ↓ / ctrl+p ctrl+n | move |
| tab / shift+tab | cycle profile filter: all → work → personal |
| ctrl+d / ctrl+u, mouse wheel | scroll preview |
| enter | `cd <session cwd>` and `exec claude --resume <id>` with that profile's `CLAUDE_CONFIG_DIR` |
| esc | clear search, then quit |

The TUI draws on stderr, so `csess -print | pbcopy` works.
