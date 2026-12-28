-- Historical identities intentionally survive account/network deletion.
-- No foreign keys with cascading deletion on audit records.
CREATE TABLE IF NOT EXISTS network_publication_grant_events (
    id varchar(32) PRIMARY KEY,
    network_id varchar(32) NOT NULL CHECK (length(trim(network_id)) > 0),
    admin_user_id varchar(32) NOT NULL CHECK (length(trim(admin_user_id)) > 0),
    action varchar(16) NOT NULL CHECK (action IN ('granted','revoked')),
    requested_by varchar(32) NOT NULL CHECK (length(trim(requested_by)) > 0),
    reason varchar(500) NOT NULL CHECK (length(trim(reason)) > 0),
    created_at timestamptz NOT NULL DEFAULT now()
);
-- statement
CREATE INDEX IF NOT EXISTS ix_network_publication_grant_events_network
    ON network_publication_grant_events(network_id, created_at, id);
-- statement
CREATE OR REPLACE FUNCTION guard_publication_grant_events_immutable()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'publication grant events are immutable' USING ERRCODE = '23514';
END;
$$;
-- statement
DROP TRIGGER IF EXISTS trg_publication_grant_events_immutable ON network_publication_grant_events;
-- statement
CREATE TRIGGER trg_publication_grant_events_immutable
BEFORE UPDATE OR DELETE OR TRUNCATE ON network_publication_grant_events
FOR EACH STATEMENT EXECUTE FUNCTION guard_publication_grant_events_immutable();
