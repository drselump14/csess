# csess

Search recent Claude Code sessions across profiles (`~/.claude-work`, `~/.claude-personal`, …), preview what each one was about, and resume it with the right `CLAUDE_CONFIG_DIR` and working directory.

Data comes straight from the session `.jsonl` files: the AI title (or `/rename` title), cwd, branch, every prompt, and the last reply. Search is local and ranked; optional AI search goes through [aichat](https://github.com/sigoden/aichat).

## Build

    go build -o csess .

## Use

    csess                       # work + personal, last 14 days
    csess -days 0               # all history
    csess -profiles default,work,personal
    csess -profiles work,lab=~/.claude-lab
    csess -all                  # include claude-mem observer sessions
    csess -print                # print the resume command instead of running it
    csess -open kitty-window    # resume in a new kitty OS window (also: kitty-tab)
    csess -open 'tmux new-window "$CSESS_CMD"'   # any sh command as the opener
    csess -ai-model ollama:llama3.2   # AI search with a local model (any aichat model id)
    csess -ai-delay 700ms       # also ask AI automatically when typing pauses
    csess -index -days 0        # summarize all sessions into the index via aichat
    csess -no-cache             # skip the index entirely

| Key | Action |
| --- | --- |
| type | local ranked search (see below) |
| ctrl+s | ask AI (aichat); list is replaced by AI-ranked sessions (`✦ AI ranked`) |
| pause typing | only with `-ai-delay`: query of 3+ chars goes to AI automatically |
| ↑ ↓ / ctrl+p ctrl+n | move |
| tab / shift+tab | cycle profile filter: all → work → personal |
| ctrl+d / ctrl+u, mouse wheel | scroll preview |
| enter | `cd <session cwd>` and `exec claude --resume <id>` with that profile's `CLAUDE_CONFIG_DIR` |
| esc | leave AI results, then clear search, then quit |

The TUI draws on stderr, so `csess -print | pbcopy` works.

### Where the session opens (`-open`)

| `-open` | Effect |
| --- | --- |
| `here` (default) | `exec claude --resume` in the current terminal, replacing csess |
| `kitty-window` | new, separate kitty process (fresh OS window), then csess exits |
| `kitty-tab` | new tab in the current kitty OS window |
| anything else | run as `sh -c`, with `CSESS_CMD` (ready-to-run resume line), `CSESS_ID`, `CSESS_CWD`, `CSESS_PROFILE`, `CSESS_CONFIG_DIR` in env |

`kitty-window` never reuses a running kitty (no `--single-instance`, no remote control), so the session can't end up inside another app's kitty instance. `kitty-tab` uses remote control (`kitty @ launch` over `$KITTY_LISTEN_ON`, needs `allow_remote_control` + `listen_on`); outside kitty it falls back to a fresh kitty window. `CSESS_OPEN` sets the default, so a launcher can do:

    CSESS_OPEN=kitty-window csess     # e.g. from an Alfred / kitty hotkey

## Search

Local, no network, ~1ms per keystroke. Sessions are ranked with BM25 over title (weighted ×3), AI summary/keywords (×2), dir/branch/profile/id (×1.5) and prompts, with a mild boost for recent sessions.

- Words don't all have to match: sessions matching more of them rank higher; at least half must match.
- Prefixes match (`auth` → `authentication`); one typo is forgiven on words of 5+ letters (`terrafrom`).
- Japanese/Chinese/Korean text is matched by character pairs, so `認証` finds `認証エラー`.
- Filler words (`where did I … the …`) are ignored.
- Time words filter by activity: `today`, `yesterday`, `this week`, `last week`, `this month`, `last month`, month names (`nov`, `march`), `3d`, `2w`. E.g. `deploy last week`.

If nothing fits, ctrl+s asks the AI, which matches on meaning (`sign-in problem` → an "oauth login loop" session).

## Index

csess keeps `~/.cache/csess/index.gob` (or `$XDG_CACHE_HOME/csess`):

- **Parse cache** — every parsed session, keyed by file size + mtime. Only new or changed `.jsonl` files are re-read; deleted ones are pruned. Startup goes from ~1.4s to ~20ms. Local only.
- **AI summaries** — `csess -index` sends sessions without a current summary to aichat in batches of 15 and stores a one-line summary + keywords for each. It is incremental: re-run any time and only new sessions, or ones that got new prompts, are summarized. Progress is saved after every batch, so ctrl+c is safe. It respects `-days`, `-profiles` and `-ai-model`. Summaries and keywords are also matched by plain keyword search.

## AI search

Ask in plain words (`where did I fix the oauth loop`, `terraform thing last week`). The newest loaded sessions, up to ~120k characters, are sent to aichat as a compact index: title, profile, dir, branch, date, plus the AI summary + keywords when indexed, or else the first ~360 chars of prompts. Summarized sessions are much smaller, so after `csess -index` one query covers far more history. The model replies with ranked entry numbers. Answers are cached per query for the run. Model: `-ai-model`, `CSESS_AI_MODEL`, or aichat's configured default.

Privacy: the AI-search index and `-index` input leave your machine if the model is remote. Use a local model if sessions hold anything sensitive.
