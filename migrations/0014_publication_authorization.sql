-- An authenticated admin starts with no publication permissions.
-- Grants must be provisioned explicitly by a trusted administrator.
CREATE TABLE IF NOT EXISTS network_publication_grants (
    admin_user_id varchar(32) NOT NULL REFERENCES admin_users(id) ON DELETE CASCADE,
    network_id varchar(32) NOT NULL REFERENCES networks(id) ON DELETE CASCADE,
    PRIMARY KEY (admin_user_id, network_id)
);
-- statement
CREATE INDEX IF NOT EXISTS ix_network_publication_grants_network
    ON network_publication_grants(network_id);
-- statement
CREATE TABLE IF NOT EXISTS publication_superadmins (
    admin_user_id varchar(32) PRIMARY KEY REFERENCES admin_users(id) ON DELETE CASCADE
);
