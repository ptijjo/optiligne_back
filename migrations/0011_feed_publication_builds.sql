ALTER TABLE feed_versions
    ADD COLUMN IF NOT EXISTS sealed_at timestamptz;

-- statement

CREATE UNIQUE INDEX IF NOT EXISTS ux_feed_versions_publication_link
ON feed_versions (network_id, id, source_version_id);

-- statement

CREATE TABLE IF NOT EXISTS network_publication_builds (
    effective_version_id varchar(32) PRIMARY KEY,
    network_id varchar(32) NOT NULL,
    source_version_id varchar(32) NOT NULL,
    fingerprint varchar(64) NOT NULL,
    manifest jsonb NOT NULL,
    requested_by varchar(32) NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),

    CONSTRAINT uq_publication_build_fingerprint
        UNIQUE (network_id, source_version_id, fingerprint),

    CONSTRAINT fk_publication_build_provenance
        FOREIGN KEY (
            network_id, effective_version_id, source_version_id
        )
        REFERENCES feed_versions (
            network_id, id, source_version_id
        )
        ON DELETE RESTRICT,

    CONSTRAINT ck_publication_build_fingerprint
        CHECK (fingerprint ~ '^[0-9a-f]{64}$'),

    CONSTRAINT ck_publication_build_author
        CHECK (btrim(requested_by) <> ''),

    CONSTRAINT ck_publication_build_manifest
        CHECK (
            jsonb_typeof(manifest) = 'object'
            AND COALESCE(manifest->>'networkId', '') = network_id
            AND COALESCE(manifest->>'sourceVersionId', '') = source_version_id
            AND COALESCE(manifest->>'sourceChecksum', '') <> ''
            AND COALESCE(manifest->>'algorithmVersion', '') <> ''
            AND COALESCE(jsonb_typeof(manifest->'assignments'), '') = 'array'
            AND COALESCE(jsonb_typeof(manifest->'corrections'), '') = 'array'
        )
);

-- statement

UPDATE feed_versions f
SET sealed_at = r.reviewed_at
FROM network_feed_source_reviews r
WHERE r.network_id = f.network_id
  AND r.feed_version_id = f.id
  AND f.sealed_at IS NULL
  AND NOT f.active;

-- statement

DO $$
BEGIN
    IF EXISTS (
        SELECT 1
        FROM network_feed_source_reviews r
        JOIN feed_versions f
          ON f.network_id = r.network_id
         AND f.id = r.feed_version_id
        WHERE f.active
           OR f.sealed_at IS DISTINCT FROM r.reviewed_at
    ) THEN
        RAISE EXCEPTION 'inconsistent reviewed feed seal';
    END IF;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION guard_feed_version_metadata()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.sealed_at IS NOT NULL
           OR (NEW.source_version_id IS NOT NULL AND NEW.active) THEN
            RAISE EXCEPTION 'invalid initial publication state'
                USING ERRCODE = '55000';
        END IF;

        RETURN NEW;
    END IF;

    IF TG_OP = 'DELETE' THEN
        IF OLD.sealed_at IS NOT NULL THEN
            RAISE EXCEPTION 'sealed feed cannot be deleted'
                USING ERRCODE = '55000';
        END IF;

        RETURN OLD;
    END IF;

    IF NEW.source_version_id IS NOT NULL AND NEW.active THEN
        RAISE EXCEPTION 'effective feed activation is disabled'
            USING ERRCODE = '55000';
    END IF;

    IF OLD.sealed_at IS NOT NULL THEN
        IF ROW(
            NEW.id, NEW.network_id, NEW.source_version_id,
            NEW.checksum, NEW.publisher, NEW.feed_version,
            NEW.start_date, NEW.end_date, NEW.active,
            NEW.created_at, NEW.sealed_at
        ) IS DISTINCT FROM ROW(
            OLD.id, OLD.network_id, OLD.source_version_id,
            OLD.checksum, OLD.publisher, OLD.feed_version,
            OLD.start_date, OLD.end_date, OLD.active,
            OLD.created_at, OLD.sealed_at
        ) THEN
            RAISE EXCEPTION 'sealed feed metadata is immutable'
                USING ERRCODE = '55000';
        END IF;

        RETURN NEW;
    END IF;

    IF NEW.sealed_at IS NOT NULL THEN
        IF NEW.active OR NOT (
            EXISTS (
                SELECT 1
                FROM network_feed_source_reviews r
                WHERE r.network_id = NEW.network_id
                  AND r.feed_version_id = NEW.id
                  AND r.reviewed_at = NEW.sealed_at
                  AND NEW.source_version_id IS NULL
            )
            OR EXISTS (
                SELECT 1
                FROM network_publication_builds b
                WHERE b.network_id = NEW.network_id
                  AND b.effective_version_id = NEW.id
                  AND b.source_version_id = NEW.source_version_id
                  AND b.created_at = NEW.sealed_at
            )
        ) THEN
            RAISE EXCEPTION 'feed seal requires a review or build'
                USING ERRCODE = '55000';
        END IF;
    END IF;

    RETURN NEW;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION seal_reviewed_feed_version()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE feed_versions
    SET sealed_at = NEW.reviewed_at
    WHERE network_id = NEW.network_id
      AND id = NEW.feed_version_id
      AND source_version_id IS NULL
      AND sealed_at IS NULL
      AND NOT active;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'source cannot be sealed'
            USING ERRCODE = '55000';
    END IF;

    RETURN NEW;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION seal_built_feed_version()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    UPDATE feed_versions
    SET sealed_at = NEW.created_at
    WHERE network_id = NEW.network_id
      AND id = NEW.effective_version_id
      AND source_version_id = NEW.source_version_id
      AND sealed_at IS NULL
      AND NOT active;

    IF NOT FOUND THEN
        RAISE EXCEPTION 'effective version cannot be sealed'
            USING ERRCODE = '55000';
    END IF;

    RETURN NEW;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION prevent_publication_build_mutation()
RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'publication builds are immutable'
        USING ERRCODE = '55000';
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION guard_sealed_feed_data()
RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    affected_query text;
    version_row record;
BEGIN
    IF TG_OP = 'INSERT' THEN
        affected_query := 'SELECT feed_version_id FROM new_rows';
    ELSIF TG_OP = 'DELETE' THEN
        affected_query := 'SELECT feed_version_id FROM old_rows';
    ELSE
        affected_query :=
            'SELECT feed_version_id FROM old_rows
             UNION
             SELECT feed_version_id FROM new_rows';
    END IF;

    FOR version_row IN EXECUTE
        'SELECT f.id, f.sealed_at
         FROM feed_versions f
         WHERE f.id IN (' || affected_query || ')
         ORDER BY f.id
         FOR SHARE'
    LOOP
        IF version_row.sealed_at IS NOT NULL THEN
            RAISE EXCEPTION 'feed version % is sealed', version_row.id
                USING ERRCODE = '55000';
        END IF;
    END LOOP;

    RETURN NULL;
END;
$$;

-- statement

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM pg_trigger
        WHERE tgrelid = 'feed_versions'::regclass
          AND tgname = 'trg_guard_feed_version_metadata'
    ) THEN
        CREATE TRIGGER trg_guard_feed_version_metadata
        BEFORE INSERT OR UPDATE OR DELETE ON feed_versions
        FOR EACH ROW
        EXECUTE FUNCTION guard_feed_version_metadata();
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_trigger
        WHERE tgrelid = 'network_feed_source_reviews'::regclass
          AND tgname = 'trg_seal_reviewed_feed'
    ) THEN
        CREATE TRIGGER trg_seal_reviewed_feed
        AFTER INSERT ON network_feed_source_reviews
        FOR EACH ROW
        EXECUTE FUNCTION seal_reviewed_feed_version();
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_trigger
        WHERE tgrelid = 'network_publication_builds'::regclass
          AND tgname = 'trg_seal_built_feed'
    ) THEN
        CREATE TRIGGER trg_seal_built_feed
        AFTER INSERT ON network_publication_builds
        FOR EACH ROW
        EXECUTE FUNCTION seal_built_feed_version();
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM pg_trigger
        WHERE tgrelid = 'network_publication_builds'::regclass
          AND tgname = 'trg_publication_build_immutable'
    ) THEN
        CREATE TRIGGER trg_publication_build_immutable
        BEFORE UPDATE OR DELETE ON network_publication_builds
        FOR EACH ROW
        EXECUTE FUNCTION prevent_publication_build_mutation();
    END IF;
END;
$$;

-- statement

DO $$
DECLARE
    table_name text;
BEGIN
    FOREACH table_name IN ARRAY ARRAY[
        'agencies',
        'routes',
        'trips',
        'stops',
        'stop_times',
        'calendars',
        'calendar_dates',
        'shapes',
        'stop_fracs',
        'route_assignments'
    ]
    LOOP
        IF NOT EXISTS (
            SELECT 1 FROM pg_trigger
            WHERE tgrelid = to_regclass(table_name)
              AND tgname = 'trg_guard_sealed_insert'
        ) THEN
            EXECUTE format(
                'CREATE TRIGGER trg_guard_sealed_insert
                 AFTER INSERT ON %I
                 REFERENCING NEW TABLE AS new_rows
                 FOR EACH STATEMENT
                 EXECUTE FUNCTION guard_sealed_feed_data()',
                table_name
            );
        END IF;

        IF NOT EXISTS (
            SELECT 1 FROM pg_trigger
            WHERE tgrelid = to_regclass(table_name)
              AND tgname = 'trg_guard_sealed_update'
        ) THEN
            EXECUTE format(
                'CREATE TRIGGER trg_guard_sealed_update
                 AFTER UPDATE ON %I
                 REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows
                 FOR EACH STATEMENT
                 EXECUTE FUNCTION guard_sealed_feed_data()',
                table_name
            );
        END IF;

        IF NOT EXISTS (
            SELECT 1 FROM pg_trigger
            WHERE tgrelid = to_regclass(table_name)
              AND tgname = 'trg_guard_sealed_delete'
        ) THEN
            EXECUTE format(
                'CREATE TRIGGER trg_guard_sealed_delete
                 AFTER DELETE ON %I
                 REFERENCING OLD TABLE AS old_rows
                 FOR EACH STATEMENT
                 EXECUTE FUNCTION guard_sealed_feed_data()',
                table_name
            );
        END IF;
    END LOOP;
END;
$$;