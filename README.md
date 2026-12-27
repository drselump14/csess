# csess

Search recent Claude Code, Antigravity, and opencode sessions across profiles (`~/.claude-work`, `~/.claude-personal`, …), preview what each one was about, and resume it with the right `CLAUDE_CONFIG_DIR` and working directory.

Data comes straight from the session `.jsonl` files: the AI title (or `/rename` title), cwd, branch, every prompt, Claude's replies, and the files it read or edited and the commands it ran. opencode sessions are read from its `~/.local/share/opencode/opencode.db` instead. Search is local and ranked, by keywords and by meaning (a local embedding model, as in mailsync). Nothing leaves the machine.

## Build

    go build -o csess .

## Use

    csess                       # default profiles; lists the last 14 days, searches all history
    csess -days 0               # list all history too
    csess -profiles default,work,personal
    csess -profiles work,lab=~/.claude-lab

Agents and profiles come from `~/.config/agents.json`, with `~/.config/csess/agents.json` merged on top (same `id` overrides, field by field); set `AGENTS_CONFIG` / `AGENTS_LOCAL_CONFIG` to point elsewhere. Add an entry to add an agent, `"exclude": ["id"]` or `"enabled": false` to drop one, and `-profiles` to override the default list.

    csess -all                  # include claude-mem observer sessions
    csess -print                # print the resume command instead of running it
    csess -open kitty-window    # resume in a new kitty OS window (also: kitty-tab)
    csess -open 'tmux new-window "$CSESS_CMD"'   # any sh command as the opener
    csess -semantic=false       # keywords only
    csess -fetch-model          # one-time model download, only if mailsync's isn't installed
    csess -index                # embed all sessions now (e.g. after editing the embedd vocab), no TUI
    csess -no-cache             # skip the index entirely
    csess -llm-config ''        # don't name topics with the local LLM (first-prompt titles)

| Key | Action |
| --- | --- |
| type | local ranked search (see below) |
| ↑ ↓ / ctrl+p ctrl+n | move |
| tab / shift+tab | cycle filter: all → 📌 pinned → work → personal |
| ctrl+e | show / hide the preview pane (shown by default). Hidden, rows take the full width: account and title, then age · folder and the match. Only drawn on terminals 110+ columns wide (`end` still jumps to the end of the search) |
| ctrl+d / ctrl+u | scroll preview (when shown) |
| mouse wheel | scroll the list, or the preview when the pointer is over it |
| click a session | open it, like enter. With the preview shown, the first click selects and the next opens |
| click in a picker | choose that option; outside the box cancels |
| enter | `cd <session cwd>` and `exec claude --resume <id>` with that profile's `CLAUDE_CONFIG_DIR` |
| ctrl+o | new session from the claude-mem summary (◆ sessions only), see below |
| ctrl+t | pin / unpin the selected session |
| ctrl+r | rename it (enter saves, esc cancels) |
| ctrl+s | sort picker: relevance (default), last active newest/oldest, started, name, folder, most prompts. ↑↓ + enter, or 1–7; the header shows `↕ <order>` when not relevance |
| ctrl+g | pins on top on/off: off (default), pinned sessions sort like the rest (still marked 📌; header shows `📌off`) |
| esc | clear search, then quit |

The TUI draws on stderr, so `csess -print | pbcopy` works.

### What each row shows

    [work] Sleep feedback "where you slept" question in climate_pilot     ← account, then headline: what it's about now
    prompt 52: also ask me where did i sleep                       ← with a query: where it matched
    ◆ 2h ago · ~/repos/climate-pilot

With the preview hidden (ctrl+e) rows take the full width in two lines: the account badge and headline, then `◆ 2h · climate-pilot` (folder = last path element, `tmp` for temp dirs) followed by the match.

- **Account:** a filled badge in the account's `color` from `agents.json` (a fixed fallback color if it has none). Never cut; a long headline is shortened instead.
- **Headline:** your `/rename` title if set; else claude-mem's latest request (first clause), since Claude's own ai-title is written from the opening prompts and goes stale in long or `/clear`-reused sessions; else that ai-title. The preview shows the ai-title as `started as:` when they differ.
- **Second line:** with no query, the latest activity (`↳` newest claude-mem observation, or the last prompt with some substance). With a query, the best place it matched, in the exchange that ranked it: field (`title`, `prompt 7`, `reply 7`, `tool 7`, `mem request`, `mem bugfix`, `mem fact`, `dir`, …) and a snippet with the matched words highlighted, prefix and typo matches included. `≈ exchange 7` means no shared words; it was found by meaning, and that exchange is the closest.
- **Preview** (ctrl+e hides it): a `Why it matched` section lists up to 8 places, best first (more query words, then heavier fields), with how many of the query's words were found. Below it, **Exchange N** shows the exchange that matched: your prompt, the matching files/commands Claude used (`ran`), and Claude's reply around the densest cluster of matched words.

### Where the session opens (`-open`)

| `-open` | Effect |
| --- | --- |
| `here` (default) | `exec claude --resume` in the current terminal, replacing csess |
| `kitty-window` | new, separate kitty process (fresh OS window), then csess exits |
| `kitty-tab` | new tab in the current kitty OS window |
| anything else | run as `sh -c`, with `CSESS_CMD` (ready-to-run resume line), `CSESS_ID`, `CSESS_CWD`, `CSESS_PROFILE`, `CSESS_CONFIG_DIR` in env |

`kitty-window` never reuses a running kitty (no `--single-instance`, no remote control), so the session can't end up inside another app's kitty instance. `kitty-tab` uses remote control (`kitty @ launch` over `$KITTY_LISTEN_ON`, needs `allow_remote_control` + `listen_on`); outside kitty it falls back to a fresh kitty window. `CSESS_OPEN` sets the default, so a launcher can do:

    CSESS_OPEN=kitty-window csess     # e.g. from an Alfred / kitty hotkey

## Pins and names

Pinned sessions (📌) come first: newest pin first when the search is empty, and, when searching, ahead of other hits in their group: pinned perfect hits, other perfect hits, pinned partial hits, the rest. So a pinned session matching some of the words doesn't bury one matching all of them. They have their own tab filter, and are loaded even when older than `-days`. Pins live in `~/.local/state/csess/pins.json` (`CSESS_PINS` overrides).

    csess pin [-title T] SESSION_ID   # pin, optionally renaming
    csess unpin SESSION_ID
    csess rename SESSION_ID TITLE...
    csess pins                        # list pinned sessions

Renaming appends the same `custom-title` record as Claude Code's `/rename`, so claude's `/resume` picker shows the name too; the transcript's mtime is kept so a rename doesn't make a session look recently active.

From inside a session, the `pin-session` skill (`~/.claude/skills/pin-session`) runs `csess pin ${CLAUDE_SESSION_ID}`: `/pin-session`, `/pin-session my title`, `/pin-session unpin`, or just "pin this session as …".

## Topics

Long sessions often drift: a `climate-pilot` session goes from Sketchybar to a feedback form to humidifier shopping. csess splits such a session into **topics**, and search results are topics rather than whole sessions:

    Humidifier placement in tatami room                       ← topic title
    prompt 66: or perhaps i should put the humidifier on…     ← where it matched, inside this topic
    work ◆ · 11h ago · ~/repos/climate-pilot · topic 6/12 of climate-pilot

- **Splitting** is local and needs the embeddings. It uses TextTiling over the per-exchange vectors: it compares the mean of the 3 substantive exchanges before each point with the 3 after it, and cuts where the dip is deeper than mean + ½ sd. A topic has at least 4 exchanges, and a session needs 6 substantive prompts to be split at all. Slash commands, `continued` and short prompts don't count. About 120 of 520 sessions split, into ~580 topics.
- **Ranking:** each topic is ranked from its own exchanges. Up to 3 topics of one session can show. A session-level hit (title, claude-mem) goes to the session's best topic. The preview shows the topic range, a `Topics` table of contents with ▶ on the current one, and only that topic's prompts. Enter resumes the whole session as before.
- **Titles:** topics are named in the background (`naming N topics…`) by the local LLM that mailsync uses for summaries. csess reads the `summary:` block of `~/.config/mailsync/config.yaml`, tries the endpoints in order (Bazzite Ollama `qwen3:8b`, then its CPU instance, then Osaurus), and marks a failed endpoint down for a minute. Each title takes ~0.2 s, and 4 run at once. Titles are cached in `~/.cache/csess/topic-titles.json`, keyed by the topic's prompts, so only new or changed topics are named. Until a topic is named, and with `-llm-config ''`, its title is its first prompt. Only the topic's prompts (each cut to 220 characters) and the project dir are sent, and only to those endpoints, which are your own machines. A `/rename` title still names the whole session.

## Startup

The TUI draws from caches (~25 ms warm, ~140 ms after idle): the parse index, the claude-mem copy, and a keyword index built in parallel. The claude-mem db and the embeddings load behind it and update the list when they land. `CSESS_TRACE=1 csess` prints per-phase timings (and background load times on exit); `CSESS_TRACE=exit` stops before the TUI.

## Search

Local, no network, ~3–12 ms per keystroke (only topic titles use the LLM, see Topics). A search covers all history; `-days` only limits the list while the search box is empty.

BM25 runs over **passages**, not whole sessions: per session one unit for its title, dir/branch/profile/id and claude-mem notes, and one unit per exchange (your prompt, Claude's reply, the files and commands it used). Weights: title ×3, dir/branch/profile/id and claude-mem summaries ×1.5, prompts and observation titles ×1, commands/files ×0.8, replies ×0.6, observation facts ×0.5. A session scores by its best unit (plus a little for its other matching units), so words that occur together in one exchange beat the same words spread over a long session. Query words typed next to each other score extra where they're adjacent in the text (checked in the top 150 units), so `OLLAMA_NUM_PARALLEL` or `launchctl kickstart` find the exact line. Mild boost for recent sessions.

**Perfect hits** come first: rows where the name, the folder and one exchange together hold **every** query word, so `csess topics bazzite` finds the exchange about topics and bazzite in the `csess` folder. Among them, the order is **name, then folder, then content**: more query words in the name first (the row's title, a topic's title, the `/rename` or ai-title), then more in the folder (the dir's last two parts, e.g. `my-project/csess`), then keyword score, which meaning only nudges (as mailsync learned, meaning mustn't bury an exact hit). Partial matches and meaning-only matches follow, fused as below.

- Words don't all have to match: sessions matching more of them rank higher; at least half must match.
- **Quotes** match exactly: `"auth"` finds the word `auth` (also in `auth_token`) but not `authentication`, and `"--num 3000"` finds that text, punctuation included. Every quoted part is required; case and line breaks don't matter; there is no prefix, typo or meaning-only matching for it. Mix with loose words: `"oauth redirect" terraform last week`. Time words and filler words inside quotes are plain text. Until the closing quote is typed, the words match loosely.
- Prefixes match (`auth` → `authentication`); one typo is forgiven on words of 5+ letters (`terrafrom`).
- Japanese/Chinese/Korean text is matched by character pairs, so `認証` finds `認証エラー`.
- Filler words (`where did I … the …`) are ignored.
- Time words filter by activity: `today`, `yesterday`, `this week`, `last week`, `this month`, `last month`, month names (`nov`, `march`), `3d`, `2w`. E.g. `deploy last week`.

### Meaning (semantic, fully local)

With the embedding model installed, every query is also matched by meaning, as in mailsync: `computer is slow` finds "Mac performance slowdown" and "Mac slow performance", though neither says "computer".

- **embedd first:** if the [embedd](../embedd) service is running (`~/.local/state/embedd/embedd.sock`, `-embedd SOCK` or `EMBEDD_SOCK`; `-embedd ''` skips it), csess gets its vectors from there, so your vocab file (`~/.config/embedd/vocab.yaml`: `azan: [prayer times, …]`) applies. Otherwise csess runs the model in-process without the vocab. The header shows which: `≈ embedd` or `≈ local`.
- **Model:** [potion-multilingual-128M](https://huggingface.co/minishlab/potion-multilingual-128M) (Model2Vec, MIT), run in pure Go: no Python, no Ollama, no server, no network. The code is mailsync's `internal/embed`, copied to `internal/embed`.
- **Shared with mailsync:** if `mailsync index model` already downloaded it (`~/.local/state/mailsync/models/potion-multilingual-128M`), csess uses that copy. Otherwise run `csess -fetch-model` (~530 MB, pinned revision, SHA-256 checked) into `~/.local/share/csess/models`. `-model DIR` or `CSESS_MODEL` points elsewhere. Without a model csess runs keywords only.
- **What's embedded:** one 256-dim vector for the session's summary (title, claude-mem summary and observation titles, then prompts; 2,000 characters) plus one per exchange (prompt + Claude's reply, 2,000 characters); a session's similarity is its closest vector, so a topic a long session reached late is found. ~7,200 vectors for ~520 sessions (11 MB cache). Vectors are cached in `~/.cache/csess/vecs.gob` by text hash under the embedder's version, so only new or changed sessions are embedded (~2 ms each). Editing the vocab or switching between embedd and local changes the version and re-embeds everything once (~1–2 s). Loading happens after the TUI is up (keywords work meanwhile); with the cache it's ~15 ms warm. To pay that cost up front, run `csess -index`: it embeds every session (all days unless `-days` is given) and exits, taking ~14 s the first time for ~520 sessions.
- **Ranking:** after the exact hits above, partial keyword hits and close meaning matches are merged by reciprocal rank fusion, with meaning weighted ×2. Keyword matching is fuzzy (half the words, prefixes, typos), so a keyword hit alone is weak evidence. A session found only by meaning (marked `≈`) needs a similarity of at least 0.45 and within 0.15 of the best match; at most 30 are added.
- **Limits:** a small static model. It knows common words and phrasing, not your own names, so `prayer times` finds sessions titled "azan" only with an embedd vocab entry for it.

## claude-mem

If the [claude-mem](https://github.com/thedotmack/claude-mem) plugin is installed, csess reads its database (`~/.claude-mem/claude-mem.db`) at startup, **read-only**. claude-mem already summarizes every session as you work, so csess uses that instead of asking an AI. Its `content_session_id` is the transcript id, so the two join directly.

- **Search:** summaries (request, investigated, learned, completed, next steps) and observations (titles, facts) are added to the session's search text. A session about "Shortcat hotkey conflicts" is found even if no prompt used those words.
- **List:** `◆` marks sessions claude-mem knows.
- **Preview:** a `claude-mem` section shows the latest Request / Completed / Learned / Next, and the last 12 observations.
- **ctrl+o:** start a *new* claude in the session's profile and dir, with the summary, next steps and recent observations as its first prompt (plus the transcript path for detail). Useful when the old session is long or compacted and resuming it is heavy. `-print` shows that command too.

The list starts from the last run's copy (`~/.cache/csess/mem.gob`) and the db is re-read in the background: ~15 ms warm, but ~250 ms after the machine has been idle, which used to delay startup. `-mem PATH` (or `CSESS_MEM_DB`) points elsewhere; `-mem ''` turns it off. If the db is missing csess works as before; if its schema changed, csess prints a warning and ignores it.

## Index

csess keeps `~/.cache/csess/index.gob` (or `$XDG_CACHE_HOME/csess`):

- **Parse cache** — every parsed session, keyed by file size + mtime. Only new or changed `.jsonl` files are re-read; deleted ones are pruned. Startup goes from ~1.4s to ~20ms. Local only.
