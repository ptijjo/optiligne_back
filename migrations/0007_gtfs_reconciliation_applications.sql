CREATE UNIQUE INDEX IF NOT EXISTS ux_reconciliation_decisions_scope
    ON gtfs_reconciliation_decisions (
        network_id,
        run_id,
        item_id,
        id
    );

CREATE UNIQUE INDEX IF NOT EXISTS ux_manual_overrides_network_override
    ON manual_overrides (network_id, id);

CREATE TABLE IF NOT EXISTS gtfs_reconciliation_applications (
    run_id       VARCHAR(32) PRIMARY KEY,
    network_id   VARCHAR(32) NOT NULL,
    requested_by VARCHAR(32) NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT ux_reconciliation_application_scope
        UNIQUE (network_id, run_id),

    CONSTRAINT fk_reconciliation_application_run
        FOREIGN KEY (network_id, run_id)
        REFERENCES gtfs_reconciliation_runs(network_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT ck_reconciliation_application_author
        CHECK (length(trim(requested_by)) > 0)
);

CREATE TABLE IF NOT EXISTS gtfs_reconciliation_application_items (
    item_id         VARCHAR(32) PRIMARY KEY,
    network_id      VARCHAR(32) NOT NULL,
    run_id          VARCHAR(32) NOT NULL,
    decision_id     VARCHAR(32),
    new_override_id VARCHAR(32),

    CONSTRAINT fk_reconciliation_application_items_run
        FOREIGN KEY (network_id, run_id)
        REFERENCES gtfs_reconciliation_applications(network_id, run_id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_reconciliation_application_items_item
        FOREIGN KEY (network_id, run_id, item_id)
        REFERENCES gtfs_reconciliation_items(network_id, run_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_reconciliation_application_items_decision
        FOREIGN KEY (network_id, run_id, item_id, decision_id)
        REFERENCES gtfs_reconciliation_decisions(
            network_id, run_id, item_id, id
        )
        ON DELETE RESTRICT,

    CONSTRAINT fk_reconciliation_application_items_override
        FOREIGN KEY (network_id, new_override_id)
        REFERENCES manual_overrides(network_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT ux_reconciliation_application_new_override
        UNIQUE (new_override_id),

    CONSTRAINT ck_reconciliation_application_item_result
        CHECK (
            decision_id IS NOT NULL
            OR new_override_id IS NOT NULL
        )
);

CREATE INDEX IF NOT EXISTS idx_reconciliation_application_items_run
    ON gtfs_reconciliation_application_items (network_id, run_id);