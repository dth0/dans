-- Managed TSIG mode. One row holds the deployment-wide mode; every request
-- reads it in its authorization snapshot. The epoch increases on each turn-on,
-- and managed rows from an earlier epoch are never read again.
CREATE TABLE tsig_mode (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    mode text NOT NULL CHECK (mode IN ('off', 'on')),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    changed_by_identity_id uuid REFERENCES identities (id) ON DELETE RESTRICT,
    changed_at timestamptz
);
INSERT INTO tsig_mode (singleton, mode, epoch) VALUES (true, 'off', 0);

-- Keys DANS owns while the mode is on. The secret is stored in plaintext
-- (ADR-0015) and never leaves the database except toward PowerDNS or the
-- create, rotate, and reveal responses.
CREATE TABLE tsig_managed_keys (
    id uuid PRIMARY KEY,
    epoch bigint NOT NULL CHECK (epoch > 0),
    upstream text COLLATE "C" NOT NULL,
    name text COLLATE "C" NOT NULL,
    algorithm text NOT NULL,
    secret text NOT NULL,
    description text NOT NULL,
    created_by_identity_id uuid NOT NULL REFERENCES identities (id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_by_identity_id uuid NOT NULL REFERENCES identities (id) ON DELETE RESTRICT,
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (epoch, upstream, name),
    UNIQUE (id, epoch),
    CONSTRAINT tsig_managed_keys_upstream CHECK (upstream <> ''),
    CONSTRAINT tsig_managed_keys_name CHECK (
        name <> '.'
        AND right(name, 1) = '.'
        AND name = lower(name)
    ),
    CONSTRAINT tsig_managed_keys_algorithm CHECK (algorithm IN ('hmac-sha256', 'hmac-sha384', 'hmac-sha512')),
    CONSTRAINT tsig_managed_keys_secret CHECK (secret <> '' AND char_length(secret) <= 1024),
    CONSTRAINT tsig_managed_keys_description CHECK (char_length(description) BETWEEN 1 AND 1024),
    CONSTRAINT tsig_managed_keys_timestamps CHECK (updated_at >= created_at)
);

-- Zones whose TSIG-ALLOW-AXFR should list a managed key. An attachment shares
-- its key's epoch, so clearing old keys clears their attachments.
CREATE TABLE tsig_managed_attachments (
    epoch bigint NOT NULL,
    upstream text COLLATE "C" NOT NULL,
    zone_name text COLLATE "C" NOT NULL,
    key_id uuid NOT NULL,
    created_by_identity_id uuid NOT NULL REFERENCES identities (id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (epoch, upstream, zone_name, key_id),
    FOREIGN KEY (key_id, epoch) REFERENCES tsig_managed_keys (id, epoch) ON DELETE CASCADE,
    CONSTRAINT tsig_managed_attachments_zone CHECK (
        right(zone_name, 1) = '.'
        AND zone_name = lower(zone_name)
    )
);
CREATE INDEX tsig_managed_attachments_key ON tsig_managed_attachments (key_id);

-- Descriptions of PowerDNS-owned keys are retired; a paired-backup rollback
-- restores them.
DROP TABLE tsig_key_descriptions;
