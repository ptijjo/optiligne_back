ALTER TABLE network_route_assignments
    ADD COLUMN IF NOT EXISTS revision BIGINT NOT NULL DEFAULT 1
        CHECK (revision > 0);

ALTER TABLE network_route_assignments
    ADD COLUMN IF NOT EXISTS revoked_at TIMESTAMPTZ;

ALTER TABLE network_route_assignments
    ADD COLUMN IF NOT EXISTS revoked_by VARCHAR(32)
        CHECK (
            (revoked_at IS NULL AND revoked_by IS NULL)
            OR
            (
                revoked_at IS NOT NULL
                AND revoked_by IS NOT NULL
                AND length(trim(revoked_by)) > 0
            )
        );

CREATE UNIQUE INDEX IF NOT EXISTS ux_network_route_assignments_network_id
    ON network_route_assignments (network_id, id);

CREATE TABLE IF NOT EXISTS network_route_assignment_events (
    network_id      VARCHAR(32) NOT NULL,
    assignment_id   VARCHAR(32) NOT NULL,
    revision        BIGINT NOT NULL,
    action          VARCHAR(16) NOT NULL,
    requested_by    VARCHAR(32) NOT NULL,
    reason          VARCHAR(500),
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    PRIMARY KEY (assignment_id, revision),

    CONSTRAINT fk_assignment_events_assignment
        FOREIGN KEY (network_id, assignment_id)
        REFERENCES network_route_assignments(network_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT ck_assignment_events_revision
        CHECK (
            (action = 'created' AND revision = 1)
            OR
            (action IN ('revoked', 'restored') AND revision > 1)
        ),

    CONSTRAINT ck_assignment_events_author
        CHECK (length(trim(requested_by)) > 0),

    CONSTRAINT ck_assignment_events_reason
        CHECK (
            (action = 'created' AND reason IS NULL)
            OR
            (
                action IN ('revoked', 'restored')
                AND reason IS NOT NULL
                AND length(trim(reason)) > 0
            )
        )
);

CREATE INDEX IF NOT EXISTS idx_assignment_events_network
    ON network_route_assignment_events (
        network_id,
        created_at
    );

INSERT INTO network_route_assignment_events (
    network_id,
    assignment_id,
    revision,
    action,
    requested_by,
    created_at
)
SELECT
    network_id,
    id,
    1,
    'created',
    created_by,
    created_at
FROM network_route_assignments
ON CONFLICT (assignment_id, revision) DO NOTHING;