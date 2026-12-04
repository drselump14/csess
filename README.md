# csess

Search recent Claude Code sessions across profiles (`~/.claude-work`, `~/.claude-personal`, …), preview what each one was about, and resume it with the right `CLAUDE_CONFIG_DIR` and working directory.

Data comes straight from the session `.jsonl` files: the AI title (or `/rename` title), cwd, branch, every prompt, and the last reply. Search is local and ranked, by keywords and by meaning (a local embedding model, as in mailsync). Nothing leaves the machine.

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
    csess -semantic=false       # keywords only
    csess -fetch-model          # one-time model download, only if mailsync's isn't installed
    csess -index                # embed all sessions now (e.g. after editing the embedd vocab), no TUI
    csess -no-cache             # skip the index entirely

| Key | Action |
| --- | --- |
| type | local ranked search (see below) |
| ↑ ↓ / ctrl+p ctrl+n | move |
| tab / shift+tab | cycle profile filter: all → work → personal |
| ctrl+d / ctrl+u, mouse wheel | scroll preview |
| enter | `cd <session cwd>` and `exec claude --resume <id>` with that profile's `CLAUDE_CONFIG_DIR` |
| ctrl+o | new session from the claude-mem summary (◆ sessions only), see below |
| esc | clear search, then quit |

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

Local, no network, ~1ms per keystroke. Sessions are ranked with BM25 over title (weighted ×3), dir/branch/profile/id (×1.5), claude-mem summaries (×1.5), prompts and claude-mem observation titles (×1), observation facts (×0.5), with a mild boost for recent sessions.

- Words don't all have to match: sessions matching more of them rank higher; at least half must match.
- Prefixes match (`auth` → `authentication`); one typo is forgiven on words of 5+ letters (`terrafrom`).
- Japanese/Chinese/Korean text is matched by character pairs, so `認証` finds `認証エラー`.
- Filler words (`where did I … the …`) are ignored.
- Time words filter by activity: `today`, `yesterday`, `this week`, `last week`, `this month`, `last month`, month names (`nov`, `march`), `3d`, `2w`. E.g. `deploy last week`.

### Meaning (semantic, fully local)

With the embedding model installed, every query is also matched by meaning, as in mailsync: `computer is slow` finds "Mac performance slowdown" and "Mac slow performance", though neither says "computer".

- **embedd first:** if the [embedd](../embedd) service is running (`~/.local/state/embedd/embedd.sock`, `-embedd SOCK` or `EMBEDD_SOCK`; `-embedd ''` skips it), csess gets its vectors from there, so your vocab file (`~/.config/embedd/vocab.yaml`: `azan: [prayer times, …]`) applies. Otherwise csess runs the model in-process without the vocab. The header shows which: `≈ embedd` or `≈ local`.
- **Model:** [potion-multilingual-128M](https://huggingface.co/minishlab/potion-multilingual-128M) (Model2Vec, MIT), run in pure Go: no Python, no Ollama, no server, no network. The code is mailsync's `internal/embed`, copied to `internal/embed`.
- **Shared with mailsync:** if `mailsync index model` already downloaded it (`~/.local/state/mailsync/models/potion-multilingual-128M`), csess uses that copy. Otherwise run `csess -fetch-model` (~530 MB, pinned revision, SHA-256 checked) into `~/.local/share/csess/models`. `-model DIR` or `CSESS_MODEL` points elsewhere. Without a model csess runs keywords only.
- **What's embedded:** one 256-dim vector per session from its title, the claude-mem summary and observation titles, then prompts (first 2,000 characters). Vectors are cached in `~/.cache/csess/vecs.gob` by text hash under the embedder's version, so only new or changed sessions are embedded (~2 ms each). Editing the vocab or switching between embedd and local changes the version and re-embeds everything once (~1–2 s). Startup with the cache: ~15 ms. To pay that cost up front, run `csess -index`: it embeds every session (all days unless `-days` is given) and exits, taking ~2 s for ~460 sessions.
- **Ranking:** keyword hits and close meaning matches are merged by reciprocal rank fusion, with meaning weighted ×2. Keyword matching is fuzzy (half the words, prefixes, typos), so a keyword hit alone is weak evidence. A session found only by meaning (marked `≈`) needs a similarity of at least 0.45 and within 0.15 of the best match; at most 30 are added.
- **Limits:** a small static model. It knows common words and phrasing, not your own names, so `prayer times` finds sessions titled "azan" only with an embedd vocab entry for it.

## claude-mem

If the [claude-mem](https://github.com/thedotmack/claude-mem) plugin is installed, csess reads its database (`~/.claude-mem/claude-mem.db`) at startup, **read-only**. claude-mem already summarizes every session as you work, so csess uses that instead of asking an AI. Its `content_session_id` is the transcript id, so the two join directly.

- **Search:** summaries (request, investigated, learned, completed, next steps) and observations (titles, facts) are added to the session's search text. A session about "Shortcat hotkey conflicts" is found even if no prompt used those words.
- **List:** `◆` marks sessions claude-mem knows.
- **Preview:** a `claude-mem` section shows the latest Request / Completed / Learned / Next, and the last 12 observations.
- **ctrl+o:** start a *new* claude in the session's profile and dir, with the summary, next steps and recent observations as its first prompt (plus the transcript path for detail). Useful when the old session is long or compacted and resuming it is heavy. `-print` shows that command too.

Loading takes ~15–25 ms. `-mem PATH` (or `CSESS_MEM_DB`) points elsewhere; `-mem ''` turns it off. If the db is missing csess works as before; if its schema changed, csess prints a warning and ignores it.

## Index

csess keeps `~/.cache/csess/index.gob` (or `$XDG_CACHE_HOME/csess`):

- **Parse cache** — every parsed session, keyed by file size + mtime. Only new or changed `.jsonl` files are re-read; deleted ones are pruned. Startup goes from ~1.4s to ~20ms. Local only.
