-- Operator-written explanations for PowerDNS TSIG keys. PowerDNS stays the only
-- store of keys and secrets; a row whose key no longer exists is an orphan.
CREATE TABLE tsig_key_descriptions (
    id uuid PRIMARY KEY,
    upstream text COLLATE "C" NOT NULL,
    powerdns_key_id text COLLATE "C" NOT NULL,
    name text COLLATE "C" NOT NULL,
    description text NOT NULL,
    created_by_identity_id uuid NOT NULL REFERENCES identities (id) ON DELETE RESTRICT,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_by_identity_id uuid NOT NULL REFERENCES identities (id) ON DELETE RESTRICT,
    updated_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (upstream, powerdns_key_id),
    CONSTRAINT tsig_key_descriptions_upstream CHECK (upstream <> ''),
    -- PowerDNS matches key IDs case-insensitively but echoes request case.
    CONSTRAINT tsig_key_descriptions_key_id CHECK (
        powerdns_key_id <> '.'
        AND right(powerdns_key_id, 1) = '.'
        AND powerdns_key_id = lower(powerdns_key_id)
    ),
    CONSTRAINT tsig_key_descriptions_name CHECK (name <> ''),
    CONSTRAINT tsig_key_descriptions_description CHECK (char_length(description) BETWEEN 1 AND 1024),
    CONSTRAINT tsig_key_descriptions_timestamps CHECK (updated_at >= created_at)
);
