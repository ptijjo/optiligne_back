ALTER TABLE feed_versions ADD COLUMN IF NOT EXISTS legacy_retired_at timestamptz;

-- statement

CREATE UNIQUE INDEX IF NOT EXISTS ux_publication_build_event_target
ON network_publication_builds (network_id, effective_version_id, fingerprint);

-- statement

CREATE UNIQUE INDEX IF NOT EXISTS ux_publication_build_event_previous
ON network_publication_builds (network_id, effective_version_id);

-- statement

CREATE TABLE IF NOT EXISTS network_publication_events (
    id varchar(32) PRIMARY KEY,
    network_id varchar(32) NOT NULL REFERENCES networks(id) ON DELETE RESTRICT,
    revision bigint NOT NULL CHECK (revision > 0),
    action varchar(16) NOT NULL CHECK (action IN ('activated', 'rolled_back')),
    previous_version_id varchar(32),
    effective_version_id varchar(32) NOT NULL,
    fingerprint varchar(64) NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
    retired_legacy_version_id varchar(32) REFERENCES feed_versions(id) ON DELETE RESTRICT,
    requested_by varchar(32) NOT NULL CHECK (btrim(requested_by) <> ''),
    reason varchar(500) NOT NULL CHECK (btrim(reason) <> ''),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    transaction_id bigint NOT NULL DEFAULT txid_current(),
    UNIQUE (network_id, revision),
    UNIQUE (retired_legacy_version_id),
    CHECK (btrim(id) <> ''),
    CHECK (previous_version_id IS DISTINCT FROM effective_version_id),
    CHECK (action <> 'rolled_back' OR previous_version_id IS NOT NULL),
    FOREIGN KEY (network_id, previous_version_id)
        REFERENCES network_publication_builds(network_id, effective_version_id)
        ON DELETE RESTRICT,
    FOREIGN KEY (network_id, effective_version_id, fingerprint)
        REFERENCES network_publication_builds(network_id, effective_version_id, fingerprint)
        ON DELETE RESTRICT
);

-- statement

-- Fail closed rather than inventing audit history for an old active official
-- or effective version. On subsequent runs, the latest event must agree.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM feed_versions f
        WHERE f.network_id IS NOT NULL AND f.active
          AND NOT EXISTS (
              SELECT 1 FROM network_publication_events e
              WHERE e.network_id = f.network_id
                AND e.effective_version_id = f.id
                AND e.revision = (
                    SELECT max(x.revision) FROM network_publication_events x
                    WHERE x.network_id = f.network_id
                )
          )
    ) OR EXISTS (
        SELECT 1 FROM network_publication_events e
        WHERE e.revision = (
            SELECT max(x.revision) FROM network_publication_events x
            WHERE x.network_id = e.network_id
        )
        AND NOT EXISTS (
            SELECT 1 FROM feed_versions f WHERE f.id = e.effective_version_id
            AND f.network_id = e.network_id AND f.kind = 'effective' AND f.active AND f.sealed_at IS NOT NULL
        )
    ) OR EXISTS (
        SELECT 1 FROM network_publication_events e
        JOIN feed_versions f ON f.id = e.retired_legacy_version_id
        WHERE f.network_id IS NOT NULL OR f.active
          OR f.legacy_retired_at IS DISTINCT FROM e.created_at
    ) OR EXISTS (
        SELECT 1 FROM feed_versions f
        WHERE f.legacy_retired_at IS NOT NULL AND NOT EXISTS (
            SELECT 1 FROM network_publication_events e
            WHERE e.retired_legacy_version_id = f.id AND e.created_at = f.legacy_retired_at
        )
    ) THEN
        RAISE EXCEPTION 'inconsistent publication activation history' USING ERRCODE = '55000';
    END IF;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION validate_publication_event()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    network_code text;
    network_enabled boolean;
    prior_revision bigint;
    prior_id varchar(32);
    current_id varchar(32);
    legacy_id varchar(32);
    legacy_count integer := 0;
    legacy_row record;
    was_published boolean;
BEGIN
    IF current_setting('transaction_isolation') <> 'read committed' THEN
        RAISE EXCEPTION 'publication requires read committed isolation' USING ERRCODE = '55000';
    END IF;
    -- Same network lock as preparation, corrections and assignments.
    SELECT code, enabled INTO network_code, network_enabled
    FROM networks WHERE id = NEW.network_id FOR UPDATE;
    IF NOT FOUND OR network_enabled IS DISTINCT FROM true THEN
        RAISE EXCEPTION 'publication network unavailable' USING ERRCODE = '55000';
    END IF;

    -- Acquire the table-level writer lock before the legacy row lock.
    -- The old importer takes SHARE ROW EXCLUSIVE before locking legacy.
    LOCK TABLE feed_versions IN SHARE ROW EXCLUSIVE MODE;

    SELECT revision, effective_version_id INTO prior_revision, prior_id
    FROM network_publication_events WHERE network_id = NEW.network_id
    ORDER BY revision DESC LIMIT 1;

    IF NEW.revision IS DISTINCT FROM (COALESCE(prior_revision, 0) + 1)
       OR NEW.previous_version_id IS DISTINCT FROM prior_id THEN
        RAISE EXCEPTION 'stale publication revision or previous version' USING ERRCODE = '55000';
    END IF;

    SELECT id INTO current_id FROM feed_versions
    WHERE network_id = NEW.network_id AND active FOR UPDATE;
    IF current_id IS DISTINCT FROM prior_id THEN
        RAISE EXCEPTION 'active version does not match history' USING ERRCODE = '55000';
    END IF;

    IF NEW.effective_version_id IS NOT DISTINCT FROM current_id THEN
        RAISE EXCEPTION 'publication target already active' USING ERRCODE = '55000';
    END IF;

    IF NOT EXISTS (
        SELECT 1
        FROM network_publication_builds b
        JOIN feed_versions f ON f.id = b.effective_version_id AND f.network_id = b.network_id
        JOIN feed_versions s ON s.id = b.source_version_id AND s.network_id = b.network_id
        JOIN network_feed_source_reviews r ON r.network_id = s.network_id AND r.feed_version_id = s.id
        WHERE b.network_id = NEW.network_id AND b.effective_version_id = NEW.effective_version_id
          AND b.fingerprint = NEW.fingerprint
          AND f.source_version_id = b.source_version_id AND f.kind = 'effective'
          AND f.sealed_at = b.created_at AND NOT f.active
          AND f.checksum = 'effective:' || b.fingerprint
          AND s.kind = 'official' AND NOT s.active AND r.status = 'approved'
          AND s.sealed_at = r.reviewed_at
    ) THEN
        RAISE EXCEPTION 'publication target is not a sealed approved build' USING ERRCODE = '55000';
    END IF;

    IF NOT EXISTS (
        SELECT 1 FROM route_assignments a WHERE a.feed_version_id = NEW.effective_version_id
    ) THEN
        RAISE EXCEPTION 'publication has no frozen assignments' USING ERRCODE = '55000';
    END IF;

    SELECT EXISTS (
        SELECT 1 FROM network_publication_events
        WHERE network_id = NEW.network_id AND effective_version_id = NEW.effective_version_id
    ) INTO was_published;
    IF (NEW.action = 'activated' AND was_published)
       OR (NEW.action = 'rolled_back' AND NOT was_published) THEN
        RAISE EXCEPTION 'invalid publication action for target history' USING ERRCODE = '55000';
    END IF;

    -- One explicit global legacy cutover. No automatic retirement.
    FOR legacy_row IN
        SELECT id FROM feed_versions WHERE network_id IS NULL AND active ORDER BY id FOR UPDATE
    LOOP
        legacy_count := legacy_count + 1;
        legacy_id := legacy_row.id;
    END LOOP;
    IF legacy_count > 1 OR
       (legacy_count = 1 AND NEW.retired_legacy_version_id IS DISTINCT FROM legacy_id) OR
       (legacy_count = 0 AND NEW.retired_legacy_version_id IS NOT NULL) THEN
        RAISE EXCEPTION 'explicit unique legacy cutover required' USING ERRCODE = '55000';
    END IF;

    IF legacy_count = 1 THEN
        IF NEW.action IS DISTINCT FROM 'activated' OR prior_revision IS NOT NULL THEN
            RAISE EXCEPTION 'legacy cutover must be a first activation' USING ERRCODE = '55000';
        END IF;
        -- The one approved historical ID normalization is RGE numeric IDs.
        -- Every old assignment must still have its line, operator and depot.
        -- This is a conservative continuity gate; it does not replace the
        -- service-level preparation fingerprint / operational checks.
        IF EXISTS (
            SELECT 1
            FROM route_assignments a
            WHERE a.feed_version_id = legacy_id AND NOT EXISTS (
                SELECT 1
                FROM routes old_route
                JOIN route_assignments target
                  ON target.feed_version_id = NEW.effective_version_id
                 AND target.operator_id = a.operator_id AND target.depot_id = a.depot_id
                JOIN routes new_route
                  ON new_route.feed_version_id = target.feed_version_id
                 AND new_route.route_id = target.route_id
                WHERE old_route.feed_version_id = legacy_id AND old_route.route_id = a.route_id
                  AND (
                      (new_route.route_id = old_route.route_id
                       AND left(new_route.route_id, length(network_code) + 1) = network_code || ':')
                      OR (network_code = 'rge' AND old_route.route_id ~ '^[0-9]+$'
                          AND new_route.route_id = 'rge:' || old_route.route_id)
                  )
                  AND new_route.short_name IS NOT DISTINCT FROM old_route.short_name
                  AND new_route.long_name IS NOT DISTINCT FROM old_route.long_name
                  AND (old_route.route_type NOT IN (712,713) OR new_route.route_type IN (712,713))
            )
        ) THEN
            RAISE EXCEPTION 'legacy assignments are not fully covered' USING ERRCODE = '55000';
        END IF;
    END IF;

    NEW.transaction_id := txid_current();
    NEW.created_at := clock_timestamp();
    RETURN NEW;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION apply_publication_event()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.previous_version_id IS NOT NULL THEN
        UPDATE feed_versions SET active = false, updated_at = NEW.created_at
        WHERE id = NEW.previous_version_id AND network_id = NEW.network_id AND active;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'previous publication not active' USING ERRCODE = '55000';
        END IF;
    END IF;
    IF NEW.retired_legacy_version_id IS NOT NULL THEN
        UPDATE feed_versions SET active = false, legacy_retired_at = NEW.created_at, updated_at = NEW.created_at
        WHERE id = NEW.retired_legacy_version_id AND network_id IS NULL AND active;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'legacy version not active' USING ERRCODE = '55000';
        END IF;
    END IF;
    UPDATE feed_versions SET active = true, updated_at = NEW.created_at
    WHERE id = NEW.effective_version_id AND network_id = NEW.network_id AND NOT active;
    IF NOT FOUND THEN
        RAISE EXCEPTION 'publication target not available' USING ERRCODE = '55000';
    END IF;
    RETURN NEW;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION guard_publication_feed_metadata()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    authorized boolean := false;
BEGIN
    IF TG_OP = 'INSERT' THEN
        IF NEW.sealed_at IS NOT NULL OR NEW.legacy_retired_at IS NOT NULL
           OR (NEW.network_id IS NOT NULL AND NEW.active)
           OR (NEW.network_id IS NULL AND NEW.active AND EXISTS (SELECT 1 FROM network_publication_events)) THEN
            RAISE EXCEPTION 'invalid initial publication state' USING ERRCODE = '55000';
        END IF;
        RETURN NEW;
    END IF;

    IF TG_OP = 'DELETE' THEN
        IF OLD.sealed_at IS NOT NULL OR OLD.legacy_retired_at IS NOT NULL
           OR (OLD.active AND EXISTS (SELECT 1 FROM feed_versions WHERE network_id IS NOT NULL)) THEN
            RAISE EXCEPTION 'protected feed cannot be deleted' USING ERRCODE = '55000';
        END IF;
        RETURN OLD;
    END IF;

    IF (OLD.active OR NEW.active) AND NEW.network_id IS DISTINCT FROM OLD.network_id THEN
        RAISE EXCEPTION 'active feed network is immutable' USING ERRCODE = '55000';
    END IF;

    IF NEW.active IS DISTINCT FROM OLD.active OR NEW.legacy_retired_at IS DISTINCT FROM OLD.legacy_retired_at THEN
        IF OLD.network_id IS NOT NULL OR NEW.network_id IS NOT NULL THEN
            SELECT EXISTS (
                SELECT 1 FROM network_publication_events e
                WHERE e.network_id = OLD.network_id AND e.transaction_id = txid_current()
                  AND e.revision = (SELECT max(x.revision) FROM network_publication_events x WHERE x.network_id=e.network_id)
                  AND ((NEW.active AND e.effective_version_id = OLD.id AND NOT OLD.active)
                       OR (NOT NEW.active AND e.previous_version_id = OLD.id AND OLD.active))
            ) INTO authorized;
            IF NOT authorized OR OLD.sealed_at IS NULL OR NEW.source_version_id IS NULL
               OR NEW.legacy_retired_at IS DISTINCT FROM OLD.legacy_retired_at THEN
                RAISE EXCEPTION 'network activation requires an audited event' USING ERRCODE = '55000';
            END IF;
        ELSE
            -- Preserve old standalone importer behavior until migration to networks.
            SELECT EXISTS (
                SELECT 1 FROM network_publication_events e
                WHERE e.retired_legacy_version_id = OLD.id AND e.transaction_id = txid_current()
                  AND OLD.active AND NOT NEW.active AND OLD.legacy_retired_at IS NULL
                  AND NEW.legacy_retired_at = e.created_at
            ) INTO authorized;
            IF NOT authorized AND (
                   OLD.legacy_retired_at IS NOT NULL OR NEW.legacy_retired_at IS NOT NULL
                   OR EXISTS (SELECT 1 FROM feed_versions WHERE network_id IS NOT NULL)
                   OR EXISTS (SELECT 1 FROM network_publication_events)
               ) THEN
                RAISE EXCEPTION 'legacy cutover requires an audited event' USING ERRCODE = '55000';
            END IF;
        END IF;
    END IF;

    IF OLD.sealed_at IS NOT NULL OR OLD.legacy_retired_at IS NOT NULL THEN
        IF ROW(
            NEW.id, NEW.network_id, NEW.source_version_id, NEW.checksum,
            NEW.publisher, NEW.feed_version, NEW.start_date, NEW.end_date,
            NEW.created_at, NEW.sealed_at, NEW.legacy_retired_at
        ) IS DISTINCT FROM ROW(
            OLD.id, OLD.network_id, OLD.source_version_id, OLD.checksum,
            OLD.publisher, OLD.feed_version, OLD.start_date, OLD.end_date,
            OLD.created_at, OLD.sealed_at, OLD.legacy_retired_at
        ) OR (NEW.active IS DISTINCT FROM OLD.active AND NOT authorized) THEN
            RAISE EXCEPTION 'sealed feed metadata is immutable' USING ERRCODE = '55000';
        END IF;
        RETURN NEW;
    END IF;

    IF NEW.network_id IS NOT NULL AND NEW.active THEN
        RAISE EXCEPTION 'active network feed must be a sealed effective version' USING ERRCODE = '55000';
    END IF;

    IF NEW.sealed_at IS NOT NULL THEN
        IF NEW.active OR NOT (
            EXISTS (
                SELECT 1 FROM network_feed_source_reviews r
                WHERE r.network_id = NEW.network_id AND r.feed_version_id = NEW.id
                  AND r.reviewed_at = NEW.sealed_at AND NEW.source_version_id IS NULL
            ) OR EXISTS (
                SELECT 1 FROM network_publication_builds b
                WHERE b.network_id = NEW.network_id AND b.effective_version_id = NEW.id
                  AND b.source_version_id = NEW.source_version_id AND b.created_at = NEW.sealed_at
            )
        ) THEN
            RAISE EXCEPTION 'feed seal requires a review or build' USING ERRCODE = '55000';
        END IF;
    END IF;
    RETURN NEW;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION guard_publication_feed_data()
RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    affected_query text;
    version_row record;
BEGIN
    IF TG_OP = 'INSERT' THEN
        affected_query := 'SELECT feed_version_id FROM new_rows';
    ELSIF TG_OP = 'DELETE' THEN
        affected_query := 'SELECT feed_version_id FROM old_rows';
    ELSE
        affected_query := 'SELECT feed_version_id FROM old_rows UNION SELECT feed_version_id FROM new_rows';
    END IF;
    FOR version_row IN EXECUTE
        'SELECT f.id, f.sealed_at, f.legacy_retired_at FROM feed_versions f
         WHERE f.id IN (' || affected_query || ') ORDER BY f.id FOR SHARE'
    LOOP
        IF version_row.sealed_at IS NOT NULL OR version_row.legacy_retired_at IS NOT NULL THEN
            RAISE EXCEPTION 'feed version % is protected', version_row.id USING ERRCODE = '55000';
        END IF;
    END LOOP;
    RETURN NULL;
END;
$$;

-- statement

CREATE OR REPLACE FUNCTION reject_publication_mutation()
RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'publication history or protected table is immutable' USING ERRCODE = '55000';
END;
$$;

-- statement

-- Keep the existing trigger names, but use distinct v2 functions. Re-running
-- migration 0011 therefore cannot reactivate the old metadata/data guards.
DROP TRIGGER IF EXISTS trg_guard_feed_version_metadata ON feed_versions;

-- statement

CREATE TRIGGER trg_guard_feed_version_metadata
BEFORE INSERT OR UPDATE OR DELETE ON feed_versions
FOR EACH ROW EXECUTE FUNCTION guard_publication_feed_metadata();

-- statement

DROP TRIGGER IF EXISTS trg_validate_publication_event ON network_publication_events;

-- statement

CREATE TRIGGER trg_validate_publication_event
BEFORE INSERT ON network_publication_events
FOR EACH ROW EXECUTE FUNCTION validate_publication_event();

-- statement

DROP TRIGGER IF EXISTS trg_apply_publication_event ON network_publication_events;

-- statement

CREATE TRIGGER trg_apply_publication_event
AFTER INSERT ON network_publication_events
FOR EACH ROW EXECUTE FUNCTION apply_publication_event();

-- statement

DROP TRIGGER IF EXISTS trg_publication_event_immutable ON network_publication_events;

-- statement

CREATE TRIGGER trg_publication_event_immutable
BEFORE UPDATE OR DELETE ON network_publication_events
FOR EACH ROW EXECUTE FUNCTION reject_publication_mutation();

-- statement

DO $$
DECLARE table_name text;
BEGIN
    FOREACH table_name IN ARRAY ARRAY[
        'agencies','routes','trips','stops','stop_times','calendars',
        'calendar_dates','shapes','stop_fracs','route_assignments'
    ] LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS trg_guard_sealed_insert ON %I',table_name);
        EXECUTE format('DROP TRIGGER IF EXISTS trg_guard_sealed_update ON %I',table_name);
        EXECUTE format('DROP TRIGGER IF EXISTS trg_guard_sealed_delete ON %I',table_name);
        EXECUTE format('CREATE TRIGGER trg_guard_sealed_insert AFTER INSERT ON %I
            REFERENCING NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION guard_publication_feed_data()',table_name);
        EXECUTE format('CREATE TRIGGER trg_guard_sealed_update AFTER UPDATE ON %I
            REFERENCING OLD TABLE AS old_rows NEW TABLE AS new_rows FOR EACH STATEMENT EXECUTE FUNCTION guard_publication_feed_data()',table_name);
        EXECUTE format('CREATE TRIGGER trg_guard_sealed_delete AFTER DELETE ON %I
            REFERENCING OLD TABLE AS old_rows FOR EACH STATEMENT EXECUTE FUNCTION guard_publication_feed_data()',table_name);
    END LOOP;
    FOREACH table_name IN ARRAY ARRAY[
        'feed_versions','agencies','routes','trips','stops','stop_times','calendars',
        'calendar_dates','shapes','stop_fracs','route_assignments',
        'network_publication_events','network_publication_builds','network_feed_source_reviews'
    ] LOOP
        EXECUTE format('DROP TRIGGER IF EXISTS trg_publication_no_truncate ON %I',table_name);
        EXECUTE format('CREATE TRIGGER trg_publication_no_truncate BEFORE TRUNCATE ON %I
            FOR EACH STATEMENT EXECUTE FUNCTION reject_publication_mutation()',table_name);
    END LOOP;
END;
$$;
