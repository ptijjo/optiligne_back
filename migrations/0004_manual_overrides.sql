CREATE UNIQUE INDEX IF NOT EXISTS ux_feed_versions_network_id
    ON feed_versions (network_id, id);

CREATE TABLE IF NOT EXISTS manual_overrides (
    id              VARCHAR(32) PRIMARY KEY,
    network_id      VARCHAR(32) NOT NULL,
    entity_kind     VARCHAR(32) NOT NULL,
    entity_id       TEXT NOT NULL,
    field           VARCHAR(64) NOT NULL,
    revision        BIGINT NOT NULL,
    base_version_id VARCHAR(32) NOT NULL,
    base_value      JSONB NOT NULL,
    desired_value   JSONB NOT NULL,
    requested_by    VARCHAR(32) NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT fk_manual_overrides_network
        FOREIGN KEY (network_id)
        REFERENCES networks(id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_manual_overrides_base
        FOREIGN KEY (network_id, base_version_id)
        REFERENCES feed_versions(network_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT ck_manual_overrides_revision
        CHECK (revision > 0),

    CONSTRAINT ck_manual_overrides_entity
        CHECK (
            length(trim(entity_kind)) > 0
            AND length(trim(entity_id)) > 0
            AND length(trim(field)) > 0
        ),

    CONSTRAINT ck_manual_overrides_author
        CHECK (length(trim(requested_by)) > 0)
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_manual_overrides_revision
    ON manual_overrides (
        network_id,
        entity_kind,
        entity_id,
        field,
        revision
    );

CREATE INDEX IF NOT EXISTS idx_manual_overrides_base_version
    ON manual_overrides (base_version_id);