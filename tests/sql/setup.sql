-- A small app for testing ask-db.sql: two organizations' notes behind row security, served as PostgREST would.
CREATE ROLE authenticator LOGIN NOINHERIT;
CREATE ROLE web_user NOLOGIN;
GRANT web_user TO authenticator;
CREATE SCHEMA api;
GRANT USAGE ON SCHEMA api TO web_user;

CREATE TABLE api.note (org int NOT NULL, body text NOT NULL);
COMMENT ON TABLE api.note IS 'Notes, one organization''s each.';
COMMENT ON COLUMN api.note.body IS 'What it says.';
ALTER TABLE api.note ENABLE ROW LEVEL SECURITY;
CREATE POLICY own_org ON api.note USING (org = (current_setting('request.jwt.claims', true)::json ->> 'org')::int);
GRANT SELECT ON api.note TO web_user;
INSERT INTO api.note VALUES (1, 'a'), (1, 'b'), (2, 'secret');

CREATE TABLE api.hidden (x int);
