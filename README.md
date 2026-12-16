# ask-db

Ask a database questions in plain English. ask-db turns a question into one read-only SQL query, runs it as the person
asking, and returns the rows, the query and (where allowed) a short answer.

It serves apps built on [PostgREST](https://postgrest.org): it never holds database passwords or signing keys. It
passes the person's own sign-in token to the app's API, so the app's own rules (roles, row-level security) decide what
they can see.

**Status: first version, not yet in use.**

## How a question works

1. The app's Ask page sends the question, with the person's token, to ask-db.
2. ask-db asks the app's database, as that person, which tables and columns they can see, with their descriptions.
3. It sends the model the question, those descriptions, the app's notes (from server config) and its corrections (from
   the app's database), and the model writes a query.
4. ask-db runs the query through the app's API. If it fails, the model gets the error and may try again, a few times.
5. The page gets the rows, the query and, where the app shares results with the model, a short answer.

Each question stands alone. To refine one, edit it and ask again.

## The pieces

**ask-db**: one Go program with no dependencies outside Go's standard library. It runs on the same server as the
apps, reachable only through each app's own site at `/ask`. Server config (not in this repo; see
[deploy/config.example.json](deploy/config.example.json)):

- API keys, readable only by the service.
- One entry per app: its PostgREST address, the provider and model, its notes for the model, and whether results may
  be shared with the model. Unknown settings are refused.

**In each app's database**: [sql/ask-db.sql](sql/ask-db.sql), added through the app's own migrations:

- `ask_run(query, settings, max_rows)`: runs one query, read-only, as the caller.
- `ask_schema()`: the tables and views the caller can read, with their columns and `COMMENT ON` descriptions. The
  descriptions live in the app's own migrations, next to the tables they describe.
- `ask_saved`: saved questions (below).
- `ask_correction` and `ask_notes()`: corrections (below).
- Only PostgREST's login role may call `set_config()` (see Safety).

**In each app**, an Ask page: the question box, the answer, a sortable table with CSV download, the query, and Save.
An example page for react-admin / ra-core apps is in this repo.

## Saved questions

Save a good answer to keep its name, question and query. Running a saved question runs the stored query directly: no
model, no cost, the same query every time. The model writes values worth changing as named settings with a default
(`months = 6`), so a saved question like "books not sold in 6 months" asks for Months when it is run.

## Corrections

Each question stands alone, so a wrong answer teaches the model nothing. A correction does: under an answer, the
person writes what the model got wrong ("a client is a row of customer, not of contact"), and the Ask page
adds it to the app's `ask_correction` table. ask-db reads the active ones with `ask_notes()`, as the person asking,
and sends them with every question after the notes, which they override where the two disagree. The newest 20,000
characters' worth are sent.

Corrections live in the app's own database, next to its data, and are edited there (turn one off with
`active = false`). Row security applies as anywhere: an app with several organizations can give each its own. An app
without `ask_notes()` simply has none.

## Providers

Each app picks a provider and model: [OpenRouter](https://openrouter.ai) first, the Anthropic API directly later.

**No training unless the app allows it.** On OpenRouter, every request first carries `data_collection: "deny"`, so
providers that store or train on data aren't used. An app whose config says `"allow_training": true` (it needs
`"zero_retention": false`) may also use models whose every host trains: when OpenRouter refuses a request because no
host meets the data policy, it is sent again allowing them. A model with any host that doesn't train is never sent to
one that does. The OpenRouter account's privacy settings must allow training too, for free and for paid models, or
OpenRouter still refuses. Each app is also limited to zero-data-retention endpoints (`zdr`) unless its config says
`"zero_retention": false`.

## What leaves the server

- The question, and the table descriptions, notes and corrections, always go to the provider.
- Result rows go only where the app's config allows it. With results kept home, the model never sees the data: it
  only writes the query, and there is no written answer. Use this for personal data (GDPR).
- Anything typed into the question goes to the provider: the Ask page says so where personal data is held.

## Safety

- Read-only is enforced by the database, not by checking the SQL text: `ask_run` refuses outside a read-only
  transaction. PostgREST runs a POST to it in one, because it's a STABLE function (the tests check this).
- The query runs as the person asking: their role, their rows. It is run as a subquery, so it can only be one SELECT.
- **`set_config()` is taken away from everyone but PostgREST's login role.** Row security usually reads who is asking
  from the request's claims, a setting. If a query could call `set_config()`, it could change the claims or the role
  and read past row security. `ask_run` also refuses if the claims or role changed while the query ran.
- While a query runs, the request's headers and cookies read as empty, so it can't read the person's token.
- Row and time limits on every query (the time limit is set in PostgREST's pre-request function: see the template).
- No database credentials or signing keys in ask-db.
- When results stay home, a failed query's error goes to the model only when it comes from the query's text (syntax,
  unknown names, limits); a data error can quote a value, so only its code is sent.

## API

    POST /ask    X-Ask-App: <app> (set by the web server)   Authorization: Bearer <the person's token>
                 {"question": "...", "model": "<optional: an id from /ask/models>"}
    200          {"answer", "query", "settings", "columns", "rows", "truncated", "cost", "model"}
    400          a model that isn't on the list     401  sign in again     422  no query worked ({"error", "answer"})
    502 / 504    the model or the app's API failed / took too long
                 (the error says why: the host's own message, and for 429 that the model is busy, as free
                 models often are, so try again shortly or pick another)

    GET /ask/models   X-Ask-App: <app>
    200          {"default": "<the app's model>", "models": [{"id", "name", "in", "out", "context", "zdr", "trains"}]}

Each question can name its own model, free or paid. The list holds the OpenRouter models that can run queries (no
batch variants, no routers), and for an app with zero retention only those with a zero-retention endpoint; `in` and
`out` are dollars per million tokens. It comes from OpenRouter's public lists and is kept an hour.

`trains` marks a model whose every host may keep and train on what it's sent; they're listed only for an app that
allows training. OpenRouter's lists don't say this, so ask-db asks its router, once a day for each model: a request
that refuses such hosts and asks for a parameter the model doesn't take is refused at "Filter by Data Policy" when no
host is left, and at "Filter by Parameters" when one is. No model runs, so it costs nothing.

A saved question doesn't go through ask-db: the page calls `ask_run(query, settings)` through the app's API.

## Getting an OpenRouter key

1. Make an account at [openrouter.ai](https://openrouter.ai).
2. Add credits on the Credits page of your account settings. OpenRouter is prepaid: questions stop when the credits
   run out, so nothing is billed beyond them.
3. On the [Privacy settings page](https://openrouter.ai/settings/privacy), turn off routing to providers that may
   train on your data, for paid and for free models (there is a setting for each), unless an app allows training:
   then turn on the ones it should use. ask-db refuses those providers anyway for apps that don't allow it.
4. On the Keys page of your account settings, create a key for ask-db. Give it a name (`ask-db`) and, if you like, a
   credit limit. The key (`sk-or-...`) is shown once: copy it.
5. Put it on the server without it showing on screen or landing in the shell's history:

       sudo install -d -m 755 /etc/ask-db
       sudo sh -c 'umask 077; read -rsp "OpenRouter key: " k; echo; printf "%s\n" "$k" > /etc/ask-db/openrouter.key'

   Then `sudo systemctl restart ask-db` if it's already running.

## Setting it up

1. `sudo ./build.sh` (tests in throwaway containers, then installs `/usr/local/bin/ask-db`). The database checks run
   the template in a Postgres container, then through this machine's own `postgrest` binary with a test key.
2. `/etc/ask-db/config.json` from [deploy/config.example.json](deploy/config.example.json), a notes file per app, and
   the OpenRouter key in `/etc/ask-db/openrouter.key` (above).
3. [deploy/ask-db.service](deploy/ask-db.service) to `/etc/systemd/system/`, then `systemctl enable --now ask-db`.
4. In each app: [sql/ask-db.sql](sql/ask-db.sql) through its migrations, the time limit, table comments, the
   [Caddy route](deploy/caddy.example), and an Ask page.

## Cost log

One line per question: time, app, user, model, tokens, estimated cost, and whether it worked. The log keeps questions,
which may hold personal data, so it has a set retention period.
