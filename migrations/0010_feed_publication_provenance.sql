ALTER TABLE feed_versions
    ADD COLUMN IF NOT EXISTS source_version_id varchar(32);

-- statement

ALTER TABLE feed_versions
    ADD COLUMN IF NOT EXISTS kind varchar(16)
    GENERATED ALWAYS AS (
        CASE
            WHEN network_id IS NULL THEN 'legacy'
            WHEN source_version_id IS NULL THEN 'official'
            ELSE 'effective'
        END
    ) STORED;

-- statement

ALTER TABLE feed_versions
    ADD COLUMN IF NOT EXISTS required_source_status varchar(16)
    GENERATED ALWAYS AS ('approved'::varchar(16)) STORED;

-- statement

CREATE UNIQUE INDEX IF NOT EXISTS
    ux_feed_versions_network_id_kind
ON feed_versions (network_id, id, kind);

-- statement

CREATE TABLE IF NOT EXISTS network_feed_source_reviews (
    network_id varchar(32) NOT NULL,
    feed_version_id varchar(32) NOT NULL,

    source_kind varchar(16)
        GENERATED ALWAYS AS ('official'::varchar(16)) STORED,

    status varchar(16) NOT NULL,
    reviewed_by varchar(32) NOT NULL,
    reason varchar(500) NOT NULL,
    reviewed_at timestamptz NOT NULL DEFAULT now(),

    PRIMARY KEY (network_id, feed_version_id),

    CONSTRAINT uq_feed_source_review_status
        UNIQUE (network_id, feed_version_id, status),

    CONSTRAINT fk_feed_source_review_official
        FOREIGN KEY (network_id, feed_version_id, source_kind)
        REFERENCES feed_versions (network_id, id, kind)
        ON DELETE RESTRICT,

    CONSTRAINT ck_feed_source_review_status
        CHECK (status IN ('approved', 'test')),

    CONSTRAINT ck_feed_source_review_author
        CHECK (btrim(reviewed_by) <> ''),

    CONSTRAINT ck_feed_source_review_reason
        CHECK (btrim(reason) <> '')
);

-- statement

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conrelid = 'feed_versions'::regclass
          AND conname = 'ck_feed_versions_publication_source'
    ) THEN
        ALTER TABLE feed_versions
            ADD CONSTRAINT ck_feed_versions_publication_source
            CHECK (
                source_version_id IS NULL
                OR (
                    network_id IS NOT NULL
                    AND source_version_id <> id
                )
            );
    END IF;
END;
$$;

-- statement

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conrelid = 'feed_versions'::regclass
          AND conname = 'fk_feed_versions_approved_source'
    ) THEN
        ALTER TABLE feed_versions
            ADD CONSTRAINT fk_feed_versions_approved_source
            FOREIGN KEY (
                network_id,
                source_version_id,
                required_source_status
            )
            REFERENCES network_feed_source_reviews (
                network_id,
                feed_version_id,
                status
            )
            ON DELETE RESTRICT;
    END IF;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION prevent_feed_source_review_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'feed source reviews are immutable'
        USING ERRCODE = '55000';
END;
$$;

-- statement

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_trigger
        WHERE tgrelid = 'network_feed_source_reviews'::regclass
          AND tgname = 'trg_feed_source_review_immutable'
          AND NOT tgisinternal
    ) THEN
        CREATE TRIGGER trg_feed_source_review_immutable
        BEFORE UPDATE OR DELETE
        ON network_feed_source_reviews
        FOR EACH ROW
        EXECUTE FUNCTION prevent_feed_source_review_mutation();
    END IF;
END;
$$;