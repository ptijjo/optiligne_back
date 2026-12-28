-- An editor grant is independent of every publication grant.
-- Deliberately no automatic backfill for existing accounts.
CREATE TABLE IF NOT EXISTS network_editor_grants (
    admin_user_id varchar(32) NOT NULL REFERENCES admin_users(id) ON DELETE CASCADE,
    network_id varchar(32) NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
    PRIMARY KEY (admin_user_id, network_id)
);
-- statement
CREATE INDEX IF NOT EXISTS ix_network_editor_grants_network
    ON network_editor_grants(network_id);
