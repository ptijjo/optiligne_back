CREATE UNIQUE INDEX IF NOT EXISTS ux_manual_overrides_network_source
    ON manual_overrides (
        network_id,
        id,
        revision,
        entity_id
    );

CREATE TABLE IF NOT EXISTS gtfs_reconciliation_runs (
    id                VARCHAR(32) PRIMARY KEY,
    network_id        VARCHAR(32) NOT NULL,
    target_version_id VARCHAR(32) NOT NULL,
    requested_by      VARCHAR(32) NOT NULL,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT uq_reconciliation_run_network
        UNIQUE (network_id, id),

    CONSTRAINT fk_reconciliation_run_network
        FOREIGN KEY (network_id)
        REFERENCES networks(id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_reconciliation_run_version
        FOREIGN KEY (network_id, target_version_id)
        REFERENCES feed_versions(network_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT ck_reconciliation_run_author
        CHECK (length(trim(requested_by)) > 0)
);

CREATE INDEX IF NOT EXISTS idx_reconciliation_runs_target
    ON gtfs_reconciliation_runs (
        network_id,
        target_version_id,
        created_at DESC
    );

CREATE TABLE IF NOT EXISTS gtfs_reconciliation_items (
    id                VARCHAR(32) PRIMARY KEY,
    run_id            VARCHAR(32) NOT NULL,
    network_id        VARCHAR(32) NOT NULL,
    override_id       VARCHAR(32) NOT NULL,
    override_revision BIGINT NOT NULL,
    entity_id         TEXT NOT NULL,

    base_value        JSONB NOT NULL,
    desired_value     JSONB NOT NULL,
    incoming_value    JSONB,
    effective_value   JSONB,

    status            VARCHAR(32) NOT NULL,

    CONSTRAINT fk_reconciliation_item_run
        FOREIGN KEY (network_id, run_id)
        REFERENCES gtfs_reconciliation_runs(network_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_reconciliation_item_override
        FOREIGN KEY (
            network_id,
            override_id,
            override_revision,
            entity_id
        )
        REFERENCES manual_overrides (
            network_id,
            id,
            revision,
            entity_id
        )
        ON DELETE RESTRICT,

    CONSTRAINT uq_reconciliation_item_entity
        UNIQUE (run_id, entity_id),

    CONSTRAINT ck_reconciliation_item_revision
        CHECK (override_revision > 0),

    CONSTRAINT ck_reconciliation_item_status
        CHECK (
            status IN (
                'preserved',
                'integrated',
                'conflict',
                'orphaned',
                'no_correction'
            )
        ),

    CONSTRAINT ck_reconciliation_item_documents
        CHECK (
            jsonb_typeof(base_value) = 'object'
            AND jsonb_typeof(desired_value) = 'object'
            AND (
                incoming_value IS NULL
                OR jsonb_typeof(incoming_value) = 'object'
            )
            AND (
                effective_value IS NULL
                OR jsonb_typeof(effective_value) = 'object'
            )
        ),

    CONSTRAINT ck_reconciliation_item_incoming
        CHECK (
            (status = 'orphaned' AND incoming_value IS NULL)
            OR
            (status <> 'orphaned' AND incoming_value IS NOT NULL)
        ),

    CONSTRAINT ck_reconciliation_item_effective
        CHECK (
            (
                status IN ('conflict', 'orphaned')
                AND effective_value IS NULL
            )
            OR
            (
                status IN (
                    'preserved',
                    'integrated',
                    'no_correction'
                )
                AND effective_value IS NOT NULL
            )
        )
);

CREATE INDEX IF NOT EXISTS idx_reconciliation_items_status
    ON gtfs_reconciliation_items (run_id, status);

CREATE INDEX IF NOT EXISTS idx_reconciliation_items_override
    ON gtfs_reconciliation_items (override_id);