CREATE UNIQUE INDEX IF NOT EXISTS ux_depots_operator_id_id
    ON depots (operator_id, id);

CREATE TABLE IF NOT EXISTS network_route_assignments (
    id              VARCHAR(32) PRIMARY KEY,
    network_id      VARCHAR(32) NOT NULL,
    route_id        VARCHAR(64) NOT NULL,
    operator_id     VARCHAR(32) NOT NULL,
    depot_id        VARCHAR(32) NOT NULL,
    created_by      VARCHAR(32) NOT NULL,
    created_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT NOW(),

    CONSTRAINT fk_network_route_assignments_network
        FOREIGN KEY (network_id)
        REFERENCES networks(id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_network_route_assignments_operator
        FOREIGN KEY (operator_id)
        REFERENCES operators(id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_network_route_assignments_depot
        FOREIGN KEY (operator_id, depot_id)
        REFERENCES depots(operator_id, id)
        ON DELETE RESTRICT,

    CONSTRAINT ck_network_route_assignments_route
        CHECK (length(trim(route_id)) > 0),

    CONSTRAINT ck_network_route_assignments_author
        CHECK (length(trim(created_by)) > 0)
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_network_route_assignments_scope
    ON network_route_assignments (
        network_id,
        route_id,
        operator_id,
        depot_id
    );

CREATE INDEX IF NOT EXISTS idx_network_route_assignments_depot
    ON network_route_assignments (
        operator_id,
        depot_id,
        network_id
    );