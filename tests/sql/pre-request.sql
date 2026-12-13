-- For the PostgREST checks: the time limit as the template describes it (1 second here), and a password for the
-- login role.
ALTER ROLE authenticator PASSWORD 'test';
CREATE FUNCTION api.pre_request() RETURNS void LANGUAGE plpgsql AS $$
BEGIN
  IF current_setting('request.path', true) = '/rpc/ask_run' THEN
    SET LOCAL statement_timeout = '1s';
  END IF;
END $$;
GRANT EXECUTE ON FUNCTION api.pre_request() TO web_user;
