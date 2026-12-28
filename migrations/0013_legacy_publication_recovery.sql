-- Explicit, one-time emergency restoration of the retired RGE legacy feed.
-- The event's effective_version_id is the failed effective publication for
-- legacy_restored; restored_legacy_version_id identifies the actual active feed.
ALTER TABLE network_publication_events
    ADD COLUMN IF NOT EXISTS restored_legacy_version_id varchar(32) REFERENCES feed_versions(id) ON DELETE RESTRICT,
    ADD COLUMN IF NOT EXISTS resumed_legacy_version_id varchar(32) REFERENCES feed_versions(id) ON DELETE RESTRICT;

-- statement

CREATE UNIQUE INDEX IF NOT EXISTS ux_publication_legacy_restored ON network_publication_events(restored_legacy_version_id);

-- statement

CREATE UNIQUE INDEX IF NOT EXISTS ux_publication_legacy_resumed ON network_publication_events(resumed_legacy_version_id);

-- statement

-- Replace the two unnamed initial checks by explicit names. Preserve all
-- other constraints, including the foreign keys and fingerprint uniqueness.
DO $$
DECLARE c record;
BEGIN
    FOR c IN SELECT conname, pg_get_constraintdef(oid) AS definition
        FROM pg_constraint WHERE conrelid='network_publication_events'::regclass AND contype='c'
    LOOP
        IF c.conname IN ('ck_publication_recovery_action','ck_publication_recovery_shape')
           OR (c.definition LIKE '%previous_version_id%IS DISTINCT FROM%effective_version_id%'
               AND c.definition NOT LIKE '%restored_legacy_version_id%')
           OR (c.definition LIKE '%action%activated%rolled_back%' AND c.definition NOT LIKE '%legacy_restored%') THEN
            EXECUTE format('ALTER TABLE network_publication_events DROP CONSTRAINT %I', c.conname);
        END IF;
    END LOOP;
END;
$$;

-- statement

ALTER TABLE network_publication_events
    ADD CONSTRAINT ck_publication_recovery_action CHECK (action IN ('activated','rolled_back','legacy_restored')),
    ADD CONSTRAINT ck_publication_recovery_shape CHECK (
        (action='legacy_restored' AND revision=2 AND previous_version_id IS NOT NULL
         AND previous_version_id=effective_version_id
         AND restored_legacy_version_id IS NOT NULL AND retired_legacy_version_id IS NULL
         AND resumed_legacy_version_id IS NULL)
        OR
        (action IN ('activated','rolled_back') AND restored_legacy_version_id IS NULL
         AND previous_version_id IS DISTINCT FROM effective_version_id
         AND (resumed_legacy_version_id IS NULL OR
              (action='activated' AND previous_version_id IS NOT NULL AND revision=3
               AND retired_legacy_version_id IS NULL)))
    );

-- statement
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM feed_versions f WHERE f.network_id IS NOT NULL AND f.active
        AND NOT EXISTS (
            SELECT 1 FROM network_publication_events e
            WHERE e.network_id=f.network_id AND e.effective_version_id=f.id
            AND e.action<>'legacy_restored' AND f.kind='effective' AND f.sealed_at IS NOT NULL
            AND e.revision=(SELECT max(x.revision) FROM network_publication_events x WHERE x.network_id=e.network_id)
        )
    ) OR EXISTS (
        SELECT 1 FROM network_publication_events e
        WHERE e.revision=(SELECT max(x.revision) FROM network_publication_events x WHERE x.network_id=e.network_id)
        AND (
            (e.action<>'legacy_restored' AND NOT EXISTS (
                SELECT 1 FROM feed_versions f WHERE f.id=e.effective_version_id
                AND f.network_id=e.network_id AND f.kind='effective' AND f.sealed_at IS NOT NULL AND f.active
            ))
            OR (e.action='legacy_restored' AND (
                NOT EXISTS (SELECT 1 FROM feed_versions f WHERE f.id=e.restored_legacy_version_id
                    AND f.network_id IS NULL AND f.legacy_retired_at IS NOT NULL AND f.active)
                OR EXISTS (SELECT 1 FROM feed_versions f WHERE f.active AND f.id<>e.restored_legacy_version_id)
            ))
        )
    ) OR EXISTS (
        SELECT 1 FROM feed_versions f WHERE f.legacy_retired_at IS NOT NULL
        AND (
            NOT EXISTS (SELECT 1 FROM network_publication_events e
                WHERE e.retired_legacy_version_id=f.id AND e.created_at=f.legacy_retired_at)
            OR f.network_id IS NOT NULL
            OR (f.active AND NOT EXISTS (SELECT 1 FROM network_publication_events e
                WHERE e.restored_legacy_version_id=f.id AND e.action='legacy_restored'
                  AND e.revision=(SELECT max(x.revision) FROM network_publication_events x WHERE x.network_id=e.network_id)
            ))
        )
    ) THEN
        RAISE EXCEPTION 'inconsistent legacy recovery publication history' USING ERRCODE='55000';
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
    prior_action varchar(16);
    prior_retired_legacy varchar(32);
    prior_restored_legacy varchar(32);
    prior_created_at timestamptz;
    resuming boolean := false;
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

    SELECT revision, effective_version_id, action, retired_legacy_version_id,
        restored_legacy_version_id, created_at
    INTO prior_revision, prior_id, prior_action, prior_retired_legacy,
        prior_restored_legacy, prior_created_at
    FROM network_publication_events WHERE network_id = NEW.network_id
    ORDER BY revision DESC LIMIT 1;

    IF NEW.revision IS DISTINCT FROM (COALESCE(prior_revision, 0) + 1)
       OR NEW.previous_version_id IS DISTINCT FROM prior_id THEN
        RAISE EXCEPTION 'stale publication revision or previous version' USING ERRCODE = '55000';
    END IF;

    SELECT id INTO current_id FROM feed_versions
    WHERE network_id = NEW.network_id AND active FOR UPDATE;
    IF NEW.action = 'legacy_restored' THEN
        -- One emergency return, directly after the first RGE cutover only.
        IF network_code IS DISTINCT FROM 'rge' OR prior_revision IS DISTINCT FROM 1
           OR prior_action IS DISTINCT FROM 'activated'
           OR prior_retired_legacy IS NULL
           OR NEW.restored_legacy_version_id IS DISTINCT FROM prior_retired_legacy
           OR NEW.effective_version_id IS DISTINCT FROM prior_id
           OR current_id IS DISTINCT FROM prior_id
           OR NOT EXISTS (
               SELECT 1 FROM network_publication_events e
               WHERE e.network_id=NEW.network_id AND e.revision=1 AND e.fingerprint=NEW.fingerprint
           )
           OR EXISTS (SELECT 1 FROM feed_versions WHERE active AND id <> prior_id) THEN
            RAISE EXCEPTION 'legacy recovery requires an isolated first cutover' USING ERRCODE = '55000';
        END IF;
        PERFORM id FROM feed_versions
        WHERE id = prior_retired_legacy AND network_id IS NULL AND NOT active
          AND legacy_retired_at = prior_created_at FOR UPDATE;
        IF NOT FOUND OR NOT EXISTS (
            SELECT 1 FROM route_assignments WHERE feed_version_id=prior_retired_legacy
        ) THEN
            RAISE EXCEPTION 'retired legacy snapshot unavailable' USING ERRCODE = '55000';
        END IF;
        NEW.transaction_id := txid_current();
        NEW.created_at := clock_timestamp();
        RETURN NEW;
    END IF;

    resuming := COALESCE(prior_action = 'legacy_restored', false);
    IF resuming THEN
        IF current_id IS NOT NULL OR NEW.action IS DISTINCT FROM 'activated'
           OR NEW.resumed_legacy_version_id IS DISTINCT FROM prior_restored_legacy
           OR NEW.retired_legacy_version_id IS NOT NULL THEN
            RAISE EXCEPTION 'explicit legacy resume required' USING ERRCODE = '55000';
        END IF;
    ELSIF current_id IS DISTINCT FROM prior_id OR NEW.resumed_legacy_version_id IS NOT NULL THEN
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
    IF resuming THEN
        IF legacy_count <> 1 OR legacy_id IS DISTINCT FROM prior_restored_legacy
           OR NOT EXISTS (SELECT 1 FROM feed_versions WHERE id=legacy_id AND legacy_retired_at IS NOT NULL)
           OR EXISTS (SELECT 1 FROM feed_versions WHERE network_id IS NOT NULL AND active) THEN
            RAISE EXCEPTION 'legacy recovery state mismatch' USING ERRCODE = '55000';
        END IF;
    ELSIF legacy_count > 1 OR
       (legacy_count = 1 AND NEW.retired_legacy_version_id IS DISTINCT FROM legacy_id) OR
       (legacy_count = 0 AND NEW.retired_legacy_version_id IS NOT NULL) OR
       (legacy_count = 1 AND EXISTS (SELECT 1 FROM feed_versions WHERE id=legacy_id AND legacy_retired_at IS NOT NULL)) THEN
        RAISE EXCEPTION 'explicit unique legacy cutover required' USING ERRCODE = '55000';
    END IF;

    IF legacy_count = 1 THEN
        IF NOT resuming AND (NEW.action IS DISTINCT FROM 'activated' OR prior_revision IS NOT NULL) THEN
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
    IF NEW.previous_version_id IS NOT NULL AND NEW.resumed_legacy_version_id IS NULL THEN
        UPDATE feed_versions SET active = false, updated_at = NEW.created_at
        WHERE id = NEW.previous_version_id AND network_id = NEW.network_id AND active;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'previous publication not active' USING ERRCODE = '55000';
        END IF;
    END IF;
    IF NEW.action = 'legacy_restored' THEN
        UPDATE feed_versions SET active=true, updated_at=NEW.created_at
        WHERE id=NEW.restored_legacy_version_id AND network_id IS NULL AND NOT active
          AND legacy_retired_at IS NOT NULL;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'retired legacy unavailable' USING ERRCODE = '55000';
        END IF;
        RETURN NEW;
    END IF;
    IF NEW.resumed_legacy_version_id IS NOT NULL THEN
        UPDATE feed_versions SET active=false, updated_at=NEW.created_at
        WHERE id=NEW.resumed_legacy_version_id AND network_id IS NULL AND active
          AND legacy_retired_at IS NOT NULL;
        IF NOT FOUND THEN
            RAISE EXCEPTION 'recovery legacy unavailable' USING ERRCODE = '55000';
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
                  AND ((NEW.active AND e.action <> 'legacy_restored' AND e.effective_version_id = OLD.id AND NOT OLD.active)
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
                WHERE e.transaction_id = txid_current()
                  AND e.revision = (SELECT max(x.revision) FROM network_publication_events x WHERE x.network_id=e.network_id)
                  AND (
                      (e.retired_legacy_version_id = OLD.id AND OLD.active AND NOT NEW.active
                       AND OLD.legacy_retired_at IS NULL AND NEW.legacy_retired_at = e.created_at)
                      OR (e.restored_legacy_version_id = OLD.id AND NOT OLD.active AND NEW.active
                          AND OLD.legacy_retired_at IS NOT NULL AND NEW.legacy_retired_at=OLD.legacy_retired_at)
                      OR (e.resumed_legacy_version_id = OLD.id AND OLD.active AND NOT NEW.active
                          AND OLD.legacy_retired_at IS NOT NULL AND NEW.legacy_retired_at=OLD.legacy_retired_at)
                  )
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
