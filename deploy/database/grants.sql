\set ON_ERROR_STOP on
BEGIN;
DO $$
BEGIN
    IF current_database() <> 'harvest' OR current_user <> 'harvest_migrator' THEN
        RAISE EXCEPTION 'Connect to harvest as harvest_migrator';
    END IF;
END
$$;
REVOKE ALL ON DATABASE harvest FROM PUBLIC;
GRANT CONNECT ON DATABASE harvest TO harvest_runtime;
REVOKE ALL ON SCHEMA public, harvest_v2 FROM PUBLIC;
GRANT USAGE ON SCHEMA public, harvest_v2 TO harvest_runtime;
GRANT SELECT ON public.harvest_goose TO harvest_runtime;
GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA harvest_v2 TO harvest_runtime;
GRANT USAGE ON ALL SEQUENCES IN SCHEMA harvest_v2 TO harvest_runtime;
REVOKE EXECUTE ON ALL ROUTINES IN SCHEMA public, harvest_v2 FROM PUBLIC;
ALTER DEFAULT PRIVILEGES REVOKE EXECUTE ON ROUTINES FROM PUBLIC;
GRANT EXECUTE ON ALL ROUTINES IN SCHEMA harvest_v2 TO harvest_runtime;
COMMIT;
