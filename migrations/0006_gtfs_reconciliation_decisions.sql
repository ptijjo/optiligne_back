CREATE UNIQUE INDEX IF NOT EXISTS ux_reconciliation_items_scope
    ON gtfs_reconciliation_items (network_id, run_id, id);

CREATE TABLE IF NOT EXISTS gtfs_reconciliation_decisions (
    id              VARCHAR(32) PRIMARY KEY,
    network_id      VARCHAR(32) NOT NULL,
    run_id          VARCHAR(32) NOT NULL,
    item_id         VARCHAR(32) NOT NULL,

    revision        BIGINT NOT NULL,
    action          VARCHAR(32) NOT NULL,
    selected_value  JSONB,

    requested_by    VARCHAR(32) NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT fk_reconciliation_decision_item
        FOREIGN KEY (network_id, run_id, item_id)
        REFERENCES gtfs_reconciliation_items (
            network_id,
            run_id,
            id
        )
        ON DELETE RESTRICT,

    CONSTRAINT uq_reconciliation_decision_revision
        UNIQUE (item_id, revision),

    CONSTRAINT ck_reconciliation_decision_revision
        CHECK (revision > 0),

    CONSTRAINT ck_reconciliation_decision_action
        CHECK (
            action IN (
                'keep_manual',
                'use_official',
                'custom_position',
                'ignore_missing'
            )
        ),

    CONSTRAINT ck_reconciliation_decision_selected
        CHECK (
            (
                action = 'ignore_missing'
                AND selected_value IS NULL
            )
            OR
            (
                action <> 'ignore_missing'
                AND selected_value IS NOT NULL
                AND jsonb_typeof(selected_value) = 'object'
            )
        ),

    CONSTRAINT ck_reconciliation_decision_author
        CHECK (length(trim(requested_by)) > 0)
);

CREATE INDEX IF NOT EXISTS idx_reconciliation_decisions_run
    ON gtfs_reconciliation_decisions (network_id, run_id);