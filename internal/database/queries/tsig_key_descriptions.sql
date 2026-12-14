-- name: ListTSIGKeyDescriptions :many
SELECT id, upstream, powerdns_key_id, name, description,
       created_by_identity_id, created_at, updated_by_identity_id, updated_at
FROM tsig_key_descriptions
WHERE upstream = $1
ORDER BY powerdns_key_id;

-- name: GetTSIGKeyDescription :one
SELECT id, upstream, powerdns_key_id, name, description,
       created_by_identity_id, created_at, updated_by_identity_id, updated_at
FROM tsig_key_descriptions
WHERE upstream = $1 AND powerdns_key_id = $2;

-- name: PutTSIGKeyDescription :one
-- Keeps the original creator; only the updater changes.
INSERT INTO tsig_key_descriptions (
    id, upstream, powerdns_key_id, name, description,
    created_by_identity_id, updated_by_identity_id
) VALUES (
    sqlc.arg('id'), sqlc.arg('upstream'), sqlc.arg('powerdns_key_id'), sqlc.arg('name'),
    sqlc.arg('description'), sqlc.arg('actor_identity_id'), sqlc.arg('actor_identity_id')
)
ON CONFLICT (upstream, powerdns_key_id) DO UPDATE SET
    name = EXCLUDED.name,
    description = EXCLUDED.description,
    updated_by_identity_id = EXCLUDED.updated_by_identity_id,
    updated_at = now()
RETURNING id, upstream, powerdns_key_id, name, description,
          created_by_identity_id, created_at, updated_by_identity_id, updated_at;

-- name: ReplaceTSIGKeyDescription :one
-- A newly created key starts a new description lifetime, replacing any orphan.
INSERT INTO tsig_key_descriptions (
    id, upstream, powerdns_key_id, name, description,
    created_by_identity_id, updated_by_identity_id
) VALUES (
    sqlc.arg('id'), sqlc.arg('upstream'), sqlc.arg('powerdns_key_id'), sqlc.arg('name'),
    sqlc.arg('description'), sqlc.arg('actor_identity_id'), sqlc.arg('actor_identity_id')
)
ON CONFLICT (upstream, powerdns_key_id) DO UPDATE SET
    id = EXCLUDED.id,
    name = EXCLUDED.name,
    description = EXCLUDED.description,
    created_by_identity_id = EXCLUDED.created_by_identity_id,
    created_at = now(),
    updated_by_identity_id = EXCLUDED.updated_by_identity_id,
    updated_at = now()
RETURNING id, upstream, powerdns_key_id, name, description,
          created_by_identity_id, created_at, updated_by_identity_id, updated_at;

-- name: DeleteTSIGKeyDescription :one
DELETE FROM tsig_key_descriptions
WHERE upstream = $1 AND powerdns_key_id = $2
RETURNING id, upstream, powerdns_key_id, name, description,
          created_by_identity_id, created_at, updated_by_identity_id, updated_at;
