-- ask-db's part of an app's database. Run it as a superuser (step 1 changes a built-in function's rights):
--
--   psql -v schema=api -v authenticator=authenticator -v web_roles='web_user' -f ask-db.sql
--
--   schema         the schema PostgREST serves
--   authenticator  PostgREST's login role
--   web_roles      the roles signed-in people get, comma-separated
--
-- It is safe to run again. Then add the time limit (step 6) and describe the tables (step 7).

\set ON_ERROR_STOP on
BEGIN;

-- 1. Only PostgREST's login role may call set_config(). ask_run runs SQL that people and models write; with
-- set_config() that SQL could change the request's claims (who's asking, which organization) or its role, and read
-- past the app's row security. PostgREST sets the role and claims as its login role, before switching to the
-- person's role. If the app's own functions call set_config() as a web role, give them the right some other way
-- (a SECURITY DEFINER function owned by a role that keeps it).
REVOKE EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION pg_catalog.set_config(text, text, boolean) TO :"authenticator";

-- 2. ask_run(query, settings, max_rows): runs one query, read-only, as the caller. {{name}} placeholders in the
-- query are replaced by the settings' values, quoted. It returns {"columns": [...], "rows": [[...], ...],
-- "truncated": bool}. While it runs, the request's headers and cookies read as empty, so a query can't read the
-- caller's token.
CREATE OR REPLACE FUNCTION :"schema".ask_run(query text, settings jsonb DEFAULT '{}', max_rows int DEFAULT 1000)
RETURNS json LANGUAGE plpgsql STABLE
SET search_path = :"schema", pg_temp
SET "request.headers" = '{}'
SET "request.cookies" = '{}'
AS $fn$
DECLARE
  claims text := current_setting('request.jwt.claims', true);
  who name := current_user;
  stmt text := regexp_replace(btrim(query), '[;[:space:]]+$', '');
  n int := least(greatest(coalesce(max_rows, 1000), 1), 10000);
  placeholder text;
  result_rows json;
BEGIN
  IF current_setting('transaction_read_only') <> 'on' THEN
    RAISE EXCEPTION 'ask_run only runs in a read-only transaction' USING ERRCODE = '25006';
  END IF;
  FOR placeholder IN SELECT DISTINCT m[1] FROM regexp_matches(stmt, '\{\{([a-z0-9_]+)\}\}', 'gi') AS m LOOP
    IF settings IS NULL OR NOT settings ? placeholder THEN
      RAISE EXCEPTION 'No value for {{%}}', placeholder USING ERRCODE = '22023';
    END IF;
    stmt := replace(stmt, '{{' || placeholder || '}}', quote_nullable(settings ->> placeholder));
  END LOOP;
  -- The query is a subquery, so it can only be one SELECT. The newline ends a trailing -- comment.
  EXECUTE format(E'SELECT coalesce(json_agg(r), ''[]'') FROM (SELECT row_to_json(q) AS r FROM (%s\n) q LIMIT %s) x',
                 stmt, n + 1) INTO result_rows;
  IF current_setting('request.jwt.claims', true) IS DISTINCT FROM claims OR current_user <> who THEN
    RAISE EXCEPTION 'The query changed who is asking' USING ERRCODE = '42501';
  END IF;
  RETURN json_build_object(
    'columns', coalesce((SELECT json_agg(e.key ORDER BY e.i) FROM json_each(result_rows -> 0) WITH ORDINALITY e(key, value, i)), '[]'),
    'rows', coalesce((SELECT json_agg((SELECT json_agg(e.value ORDER BY e.i)
                                         FROM json_each(r.value) WITH ORDINALITY e(key, value, i)) ORDER BY r.i)
                        FROM json_array_elements(result_rows) WITH ORDINALITY r(value, i) WHERE r.i <= n), '[]'),
    'truncated', json_array_length(result_rows) > n);
END
$fn$;

-- 3. ask_schema(): the tables and views in the schema the caller can read, with their columns and comments.
CREATE OR REPLACE FUNCTION :"schema".ask_schema() RETURNS json LANGUAGE sql STABLE
SET search_path = :"schema", pg_temp
AS $fn$
  SELECT coalesce(json_agg(json_build_object(
           'name', c.relname,
           'kind', CASE WHEN c.relkind IN ('v', 'm') THEN 'view' ELSE 'table' END,
           'comment', obj_description(c.oid, 'pg_class'),
           'columns', (SELECT json_agg(json_build_object('name', a.attname, 'type', format_type(a.atttypid, a.atttypmod),
                                                        'comment', col_description(c.oid, a.attnum)) ORDER BY a.attnum)
                         FROM pg_attribute a
                        WHERE a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
                          AND has_column_privilege(c.oid, a.attnum, 'SELECT')))
           ORDER BY c.relname), '[]')
    FROM pg_class c
   WHERE c.relnamespace = current_schema()::text::regnamespace
     AND c.relkind IN ('r', 'v', 'm', 'p', 'f')
     AND c.relname NOT IN ('ask_saved', 'ask_correction')
     AND has_table_privilege(c.oid, 'SELECT')
$fn$;

-- 4. Saved questions: run one with ask_run(query, settings), with the person's own values for the settings.
-- Everyone with a web role shares them; add row security if they shouldn't.
CREATE TABLE IF NOT EXISTS :"schema".ask_saved (
  id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  name     text NOT NULL CHECK (btrim(name) <> ''),
  question text,
  query    text NOT NULL CHECK (btrim(query) <> ''),
  settings jsonb NOT NULL DEFAULT '{}' CHECK (jsonb_typeof(settings) = 'object'),
  saved_by text DEFAULT nullif(current_setting('request.jwt.claims', true), '')::json ->> 'email',
  saved_at timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE :"schema".ask_saved IS 'Saved ask-db questions: run the query with ask_run(query, settings).';

-- 5. Corrections: what the app's people tell the model after an answer goes wrong ("a client is a row of
-- customer, not of contact"). ask_notes() gives the model the active ones with every question, oldest first; turn one
-- off with active = false. Everyone with a web role shares them; add row security if they shouldn't (an app with
-- several organizations usually wants each to have its own).
CREATE TABLE IF NOT EXISTS :"schema".ask_correction (
  id       bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
  note     text NOT NULL CHECK (btrim(note) <> '' AND length(note) <= 2000),
  question text,
  active   boolean NOT NULL DEFAULT true,
  added_by text DEFAULT nullif(current_setting('request.jwt.claims', true), '')::json ->> 'email',
  added_at timestamptz NOT NULL DEFAULT now()
);
COMMENT ON TABLE :"schema".ask_correction IS
  'Corrections for ask-db''s model: ask_notes() sends the active ones with every question.';

CREATE OR REPLACE FUNCTION :"schema".ask_notes() RETURNS json LANGUAGE sql STABLE
SET search_path = :"schema", pg_temp
AS $fn$
  SELECT coalesce(json_agg(note ORDER BY added_at, id), '[]')
    FROM (SELECT note, added_at, id FROM ask_correction WHERE active ORDER BY added_at DESC, id DESC LIMIT 200) c
$fn$;

REVOKE ALL ON FUNCTION :"schema".ask_run(text, jsonb, int), :"schema".ask_schema(), :"schema".ask_notes() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION :"schema".ask_run(text, jsonb, int), :"schema".ask_schema(), :"schema".ask_notes() TO :web_roles;
GRANT SELECT, INSERT, UPDATE, DELETE ON :"schema".ask_saved, :"schema".ask_correction TO :web_roles;

COMMIT;

-- 6. A time limit. A function can't limit the statement it runs in, so set it before: in PostgREST's
-- db-pre-request function (add these lines to yours, or create one and set db-pre-request = "<schema>.pre_request").
--
--   CREATE FUNCTION api.pre_request() RETURNS void LANGUAGE plpgsql AS $$
--   BEGIN
--     IF current_setting('request.path', true) = '/rpc/ask_run' THEN
--       SET LOCAL statement_timeout = '15s';
--     END IF;
--   END $$;
--
-- 7. Describe the tables and columns with COMMENT ON in the app's own migrations: ask_schema() gives the model
-- those comments, and they're the best way to make its queries right.
