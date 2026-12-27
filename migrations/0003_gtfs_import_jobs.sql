BEGIN;

CREATE TABLE IF NOT EXISTS gtfs_import_jobs (
    id VARCHAR(32) PRIMARY KEY,

    network_id VARCHAR(32) NOT NULL,
    requested_by VARCHAR(32) NOT NULL,

    archive_name VARCHAR(255) NOT NULL,
    archive_bytes BIGINT NOT NULL,

    status VARCHAR(16) NOT NULL,

    version_id VARCHAR(32),
    created_new BOOLEAN,

    error_code VARCHAR(64) NOT NULL DEFAULT '',

    attempts INTEGER NOT NULL DEFAULT 0,

    lease_token VARCHAR(32),
    lease_until TIMESTAMPTZ,

    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,

    created_at TIMESTAMPTZ NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,

    CONSTRAINT fk_gtfs_import_jobs_network
        FOREIGN KEY (network_id)
        REFERENCES networks(id)
        ON DELETE RESTRICT,

    CONSTRAINT fk_gtfs_import_jobs_version
        FOREIGN KEY (version_id)
        REFERENCES feed_versions(id)
        ON DELETE RESTRICT,

    CONSTRAINT ck_gtfs_import_jobs_status
        CHECK (status IN (
            'pending',
            'running',
            'succeeded',
            'failed'
        ))
);

CREATE INDEX IF NOT EXISTS idx_gtfs_import_jobs_network_id
    ON gtfs_import_jobs(network_id);

CREATE INDEX IF NOT EXISTS idx_gtfs_import_jobs_claim
    ON gtfs_import_jobs(status, created_at);

CREATE UNIQUE INDEX IF NOT EXISTS ux_gtfs_import_jobs_network_open
    ON gtfs_import_jobs(network_id)
    WHERE status = 'pending' OR status = 'running';

COMMIT;