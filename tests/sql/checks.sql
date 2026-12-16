-- Run as a superuser after setup.sql and ask-db.sql. Each block acts as PostgREST does: as the login role it sets
-- the role and claims in one statement, then runs the call as the person.
\set ON_ERROR_STOP on
\o /dev/null

-- PostgREST's login role can still set the role and claims; a request runs read-only, as org 1.
BEGIN READ ONLY;
SET LOCAL ROLE authenticator;
SELECT set_config('role', 'web_user', true), set_config('request.jwt.claims', '{"org": 1, "email": "ann@example.org"}', true),
       set_config('request.headers', '{"authorization": "Bearer secret-token"}', true);
DO $$
DECLARE r json;
BEGIN
  ASSERT current_user = 'web_user', 'role switched';

  r := api.ask_run('select body as "Note" from note order by body;  ');
  ASSERT r::jsonb = '{"columns": ["Note"], "rows": [["a"], ["b"]], "truncated": false}', 'row security: ' || r;

  r := api.ask_run('select 2 as b, 1 as a -- trailing comment');
  ASSERT (r -> 'columns')::jsonb = '["b", "a"]', 'column order: ' || r;

  r := api.ask_run('select * from note where false');
  ASSERT (r -> 'rows')::jsonb = '[]' AND (r -> 'columns')::jsonb = '[]', 'no rows: ' || r;

  r := api.ask_run('select {{n}}::int + 1 as x, {{s}} as s, {{n}}::int as again', '{"n": 41, "s": "it''s; drop"}');
  ASSERT (r -> 'rows')::jsonb = '[[42, "it''s; drop", 41]]', 'settings: ' || r;

  r := api.ask_run('select generate_series(1, 5) as n', '{}', 3);
  ASSERT json_array_length(r -> 'rows') = 3 AND (r ->> 'truncated')::bool, 'truncated: ' || r;

  r := api.ask_run($q$select current_setting('request.headers', true) as h$q$);
  ASSERT r -> 'rows' -> 0 ->> 0 = '{}', 'headers hidden: ' || r;
  ASSERT current_setting('request.headers') LIKE '%secret-token%', 'headers back after ask_run';

  BEGIN
    PERFORM api.ask_run($q$select set_config('request.jwt.claims', '{"org": 2}', true)$q$);
    RAISE EXCEPTION 'set_config ran';
  EXCEPTION WHEN insufficient_privilege THEN NULL;
  END;
  BEGIN
    PERFORM api.ask_run($q$select set_config('role', 'authenticator', true)$q$);
    RAISE EXCEPTION 'set_config ran';
  EXCEPTION WHEN insufficient_privilege THEN NULL;
  END;
  BEGIN
    PERFORM api.ask_run('select {{missing}} as x');
    RAISE EXCEPTION 'missing setting ran';
  EXCEPTION WHEN invalid_parameter_value THEN NULL;
  END;
  BEGIN
    PERFORM api.ask_run('select 1; select 2');
    RAISE EXCEPTION 'two statements ran';
  EXCEPTION WHEN syntax_error THEN NULL;
  END;
  BEGIN
    PERFORM api.ask_run('select * from hidden');
    RAISE EXCEPTION 'hidden table read';
  EXCEPTION WHEN insufficient_privilege THEN NULL;
  END;

  r := api.ask_schema();
  ASSERT json_array_length(r) = 1 AND r -> 0 ->> 'name' = 'note' AND r -> 0 ->> 'comment' LIKE 'Notes%'
     AND r -> 0 -> 'columns' -> 1 ->> 'comment' = 'What it says.', 'schema: ' || r;
END $$;
ROLLBACK;

-- Outside a read-only transaction, ask_run refuses.
BEGIN;
SET LOCAL ROLE authenticator;
SELECT set_config('role', 'web_user', true), set_config('request.jwt.claims', '{"org": 1}', true);
DO $$
BEGIN
  PERFORM api.ask_run('select 1 as one');
  RAISE EXCEPTION 'ran read-write';
EXCEPTION WHEN read_only_sql_transaction THEN NULL;
END $$;
ROLLBACK;

-- Saving a question records who saved it; org 2 sees its own notes only.
BEGIN;
SET LOCAL ROLE authenticator;
SELECT set_config('role', 'web_user', true), set_config('request.jwt.claims', '{"org": 2, "email": "bo@example.org"}', true);
DO $$
DECLARE who text;
BEGIN
  INSERT INTO api.ask_saved (name, query, settings) VALUES ('Notes', 'select body from note', '{}') RETURNING saved_by INTO who;
  ASSERT who = 'bo@example.org', 'saved_by: ' || coalesce(who, 'null');
END $$;
ROLLBACK;

BEGIN READ ONLY;
SET LOCAL ROLE authenticator;
SELECT set_config('role', 'web_user', true), set_config('request.jwt.claims', '{"org": 2}', true);
DO $$
BEGIN
  ASSERT (api.ask_run('select body from note') -> 'rows')::jsonb = '[["secret"]]', 'org 2';
END $$;
ROLLBACK;

-- A web role can't call set_config() directly either.
BEGIN;
SET LOCAL ROLE web_user;
DO $$
BEGIN
  PERFORM set_config('request.jwt.claims', '{}', true);
  RAISE EXCEPTION 'set_config ran';
EXCEPTION WHEN insufficient_privilege THEN NULL;
END $$;
ROLLBACK;

-- Corrections: who added one is recorded; ask_notes gives the active ones, oldest first; ask_schema leaves them out.
BEGIN;
SET LOCAL ROLE authenticator;
SELECT set_config('role', 'web_user', true), set_config('request.jwt.claims', '{"org": 1, "email": "ann@example.org"}', true);
DO $$
DECLARE who text;
BEGIN
  INSERT INTO api.ask_correction (note, question, added_at) VALUES ('Older.', 'q', now() - interval '1 day')
    RETURNING added_by INTO who;
  ASSERT who = 'ann@example.org', 'added_by: ' || coalesce(who, 'null');
  INSERT INTO api.ask_correction (note) VALUES ('Newer.');
  INSERT INTO api.ask_correction (note, active) VALUES ('Off.', false);
  ASSERT api.ask_notes()::jsonb = '["Older.", "Newer."]', 'ask_notes: ' || api.ask_notes();
  ASSERT (SELECT bool_and(t ->> 'name' NOT IN ('ask_saved', 'ask_correction')) FROM json_array_elements(api.ask_schema()) t),
         'ask_schema lists corrections';
  BEGIN
    INSERT INTO api.ask_correction (note) VALUES ('  ');
    RAISE EXCEPTION 'empty correction saved';
  EXCEPTION WHEN check_violation THEN NULL;
  END;
END $$;
ROLLBACK;

\echo 'SQL checks: PASS'
