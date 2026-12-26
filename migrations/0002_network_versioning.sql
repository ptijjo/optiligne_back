-- Introduction du versionnement multi-réseaux.
-- À exécuter dans une transaction.
-- Aucune suppression de données GTFS.

CREATE TABLE IF NOT EXISTS networks (
    id         VARCHAR(32) PRIMARY KEY,
    code       VARCHAR(64) NOT NULL,
    name       VARCHAR(255) NOT NULL,
    timezone   VARCHAR(64) NOT NULL,
    enabled    BOOLEAN NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE UNIQUE INDEX IF NOT EXISTS ux_networks_code
    ON networks (code);

ALTER TABLE feed_versions
    ADD COLUMN IF NOT EXISTS network_id VARCHAR(32);

ALTER TABLE feed_versions
    ALTER COLUMN checksum SET NOT NULL;

CREATE INDEX IF NOT EXISTS idx_feed_versions_network_id
    ON feed_versions (network_id);

DO $$
BEGIN
    IF NOT EXISTS (
        SELECT 1
        FROM pg_constraint
        WHERE conname = 'fk_feed_versions_network'
          AND conrelid = 'feed_versions'::regclass
    ) THEN
        ALTER TABLE feed_versions
            ADD CONSTRAINT fk_feed_versions_network
            FOREIGN KEY (network_id)
            REFERENCES networks (id)
            ON DELETE RESTRICT;
    END IF;
END
$$;

-- Un checksum unique à l'intérieur d'un réseau.
CREATE UNIQUE INDEX IF NOT EXISTS
    ux_feed_versions_network_checksum
    ON feed_versions (network_id, checksum)
    WHERE network_id IS NOT NULL;

-- Conservation de l'unicité historique.
CREATE UNIQUE INDEX IF NOT EXISTS
    ux_feed_versions_legacy_checksum
    ON feed_versions (checksum)
    WHERE network_id IS NULL;

-- Une seule version active par réseau.
CREATE UNIQUE INDEX IF NOT EXISTS
    ux_feed_versions_network_active
    ON feed_versions (network_id)
    WHERE network_id IS NOT NULL AND active = true;

-- Suppression des anciennes contraintes globales,
-- après installation des nouvelles contraintes.

ALTER TABLE feed_versions
    DROP CONSTRAINT IF EXISTS feed_versions_checksum_key;

ALTER TABLE feed_versions
    DROP CONSTRAINT IF EXISTS uni_feed_versions_checksum;

DROP INDEX IF EXISTS idx_feed_versions_checksum;