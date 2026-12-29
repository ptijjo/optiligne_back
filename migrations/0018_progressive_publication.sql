-- Progressive network publication without retiring the shared legacy feed.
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

    -- The historical feed may coexist with independently published networks.
    -- Explicit retirement and emergency recovery retain their isolated semantics.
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
       (NEW.retired_legacy_version_id IS NOT NULL AND
        (legacy_count <> 1 OR NEW.retired_legacy_version_id IS DISTINCT FROM legacy_id)) OR
       (legacy_count = 1 AND EXISTS (SELECT 1 FROM feed_versions WHERE id=legacy_id AND legacy_retired_at IS NOT NULL)) THEN
        RAISE EXCEPTION 'invalid legacy publication state' USING ERRCODE = '55000';
    END IF;

    IF NEW.retired_legacy_version_id IS NOT NULL AND (
           network_code IS DISTINCT FROM 'rge' OR NEW.action IS DISTINCT FROM 'activated'
           OR prior_revision IS NOT NULL OR EXISTS (
               SELECT 1 FROM feed_versions WHERE active AND network_id IS NOT NULL
           )
       ) THEN
        RAISE EXCEPTION 'legacy cutover must be an isolated first RGE activation' USING ERRCODE = '55000';
    END IF;

    -- While legacy remains active, only a network's own identifiers can
    -- replace its sector. The legacy numeric RGE mapping is read-only.
    IF legacy_count = 1 AND NOT resuming AND NEW.retired_legacy_version_id IS NULL THEN
        IF btrim(network_code) = '' OR position(':' in network_code) > 0 OR EXISTS (
            SELECT 1 FROM route_assignments a
            WHERE a.feed_version_id = NEW.effective_version_id
              AND (left(a.route_id, length(network_code) + 1) <> network_code || ':'
                   OR length(a.route_id) <= length(network_code) + 1)
        ) THEN
            RAISE EXCEPTION 'progressive publication requires network-prefixed assignments' USING ERRCODE = '55000';
        END IF;
    END IF;

    -- Only the first progressive publication needs continuity against
    -- its legacy sector. Later intentional removals must not reappear.
    -- Global retirement/resume still require coverage of the entire feed.
    IF legacy_count = 1 AND (resuming OR NEW.retired_legacy_version_id IS NOT NULL OR prior_revision IS NULL) THEN
        -- The one approved historical ID normalization is RGE numeric IDs.
        -- Every old assignment must still have its line, operator and depot.
        -- This is a conservative continuity gate; it does not replace the
        -- service-level preparation fingerprint / operational checks.
        IF EXISTS (
            SELECT 1
            FROM route_assignments a
            WHERE a.feed_version_id = legacy_id
              AND (resuming OR NEW.retired_legacy_version_id IS NOT NULL
                   OR left(a.route_id, length(network_code) + 1) = network_code || ':'
                   OR (network_code = 'rge' AND a.route_id ~ '^[0-9]+$'))
              AND NOT EXISTS (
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
