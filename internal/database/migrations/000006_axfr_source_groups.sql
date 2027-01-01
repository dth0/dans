CREATE TABLE axfr_mode (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    mode text NOT NULL CHECK (mode IN ('off', 'on')),
    epoch bigint NOT NULL CHECK (epoch >= 0),
    changed_by_identity_id uuid REFERENCES identities (id),
    changed_at timestamptz
);
INSERT INTO axfr_mode (mode, epoch) VALUES ('off', 0);

CREATE TABLE axfr_source_groups (
    id uuid PRIMARY KEY,
    upstream text COLLATE "C" NOT NULL CHECK (upstream <> ''),
    name text COLLATE "C" NOT NULL CHECK (name = btrim(name) AND name <> ''),
    description text NOT NULL DEFAULT '',
    sources text[] NOT NULL,
    auto_ns boolean NOT NULL DEFAULT false,
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_by_identity_id uuid NOT NULL REFERENCES identities (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_by_identity_id uuid NOT NULL REFERENCES identities (id),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK (auto_ns OR cardinality(sources) > 0),
    UNIQUE (upstream, name),
    UNIQUE (upstream, id)
);

CREATE TABLE axfr_attachments (
    epoch bigint NOT NULL CHECK (epoch > 0),
    upstream text COLLATE "C" NOT NULL,
    zone_name text COLLATE "C" NOT NULL CHECK (right(zone_name, 1) = '.' AND zone_name = lower(zone_name)),
    group_id uuid NOT NULL,
    created_by_identity_id uuid NOT NULL REFERENCES identities (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (epoch, upstream, zone_name, group_id),
    FOREIGN KEY (upstream, group_id) REFERENCES axfr_source_groups (upstream, id) ON DELETE RESTRICT
);
CREATE INDEX axfr_attachments_usage ON axfr_attachments (upstream, group_id, epoch, zone_name);

-- A pending removal must survive detachment of the last group.
CREATE TABLE axfr_owned_sources (
    epoch bigint NOT NULL CHECK (epoch > 0),
    upstream text COLLATE "C" NOT NULL CHECK (upstream <> ''),
    zone_name text COLLATE "C" NOT NULL CHECK (right(zone_name, 1) = '.' AND zone_name = lower(zone_name)),
    source text COLLATE "C" NOT NULL CHECK (source <> ''),
    raw_value text NOT NULL CHECK (raw_value <> ''),
    PRIMARY KEY (epoch, upstream, zone_name, source)
);
