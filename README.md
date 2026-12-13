# ask-db

Ask a database questions in plain English. ask-db turns a question into one read-only SQL query, runs it as the person
asking, and returns the rows, the query and (where allowed) a short answer.

It serves apps built on [PostgREST](https://postgrest.org): it never holds database passwords or signing keys. It
passes the person's own sign-in token to the app's API, so the app's own rules (roles, row-level security) decide what
they can see.

**Status: design.** No code yet; this README is the plan.

## How a question works

1. The app's Ask page sends the question, with the person's token, to ask-db.
2. ask-db asks the app's database, as that person, which tables and columns they can see, with their descriptions.
3. It sends the model the question, those descriptions and the app's notes (from server config), and the model writes
   a query.
4. ask-db runs the query through the app's API. If it fails, the model gets the error and may try again, a few times.
5. The page gets the rows, the query and, where the app shares results with the model, a short answer.

Each question stands alone. To refine one, edit it and ask again.

## The pieces

**ask-db**: one Go program. It runs on the same server as the apps, reachable only through each app's own site at
`/ask`. Server config (not in this repo):

- API keys, readable only by the service.
- One entry per app: its PostgREST address, the provider and model, its notes for the model, and whether results may
  be shared with the model.

**In each app's database**, from a template in this repo, added through the app's own migrations:

- `ask_run(query, settings)`: runs one query. It refuses unless the transaction is read-only, and caps the rows and the
  time.
- `ask_schema()`: the tables and columns the caller can see, with their comments. The descriptions are
  `COMMENT ON` text kept in the app's own migrations, next to the tables they describe.
- `ask_saved`: saved questions (below).

**In each app**, an Ask page: the question box, the answer, a sortable table with CSV download, the query, and Save.
An example page for react-admin / ra-core apps is in this repo.

## Saved questions

Save a good answer to keep its name, question and query. Running a saved question runs the stored query directly: no
model, no cost, the same query every time. The model writes values worth changing as named settings with a default
(`months = 6`), so a saved question like "books not sold in 6 months" asks for Months when it is run.

## Providers

Each app picks a provider and model: [OpenRouter](https://openrouter.ai) first, the Anthropic API directly later.

**No training, ever.** On OpenRouter, every request forbids providers that collect or train on data, and asks for
zero-retention routing where it's offered: this doesn't rely on account settings. Config that would allow training
is refused at start.

## What leaves the server

- The question, and the table descriptions and notes, always go to the provider.
- Result rows go only where the app's config allows it. With results kept home, the model never sees the data: it
  only writes the query, and there is no written answer. Use this for personal data (GDPR).
- Anything typed into the question goes to the provider: the Ask page says so where personal data is held.

## Safety

- Read-only is enforced by the database, not by checking the SQL text.
- The query runs as the person asking: their role, their rows.
- Row and time limits on every query.
- No database credentials or signing keys in ask-db.

## Cost log

One line per question: time, app, user, model, tokens, estimated cost, and whether it worked. The log keeps questions,
which may hold personal data, so it has a set retention period.
