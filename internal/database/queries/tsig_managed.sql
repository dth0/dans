-- name: GetTSIGMode :one
SELECT mode, epoch, changed_by_identity_id, changed_at
FROM tsig_mode
WHERE singleton = true;

-- name: LockTSIGMode :one
SELECT mode, epoch, changed_by_identity_id, changed_at
FROM tsig_mode
WHERE singleton = true
FOR UPDATE;

-- name: SetTSIGMode :one
-- Turning the mode on starts a new epoch; turning it off keeps the epoch.
UPDATE tsig_mode
SET mode = sqlc.arg('mode'),
    epoch = CASE WHEN sqlc.arg('mode')::text = 'on' THEN epoch + 1 ELSE epoch END,
    changed_by_identity_id = sqlc.arg('actor_identity_id'),
    changed_at = now()
WHERE singleton = true
RETURNING mode, epoch, changed_by_identity_id, changed_at;

-- name: DeleteTSIGManagedKeysBeforeEpoch :execrows
DELETE FROM tsig_managed_keys WHERE epoch < sqlc.arg('epoch');

-- name: ListTSIGManagedKeys :many
SELECT id, epoch, upstream, name, algorithm, secret, description,
       created_by_identity_id, created_at, updated_by_identity_id, updated_at
FROM tsig_managed_keys
WHERE epoch = $1 AND upstream = $2
ORDER BY name;

-- name: GetTSIGManagedKey :one
SELECT id, epoch, upstream, name, algorithm, secret, description,
       created_by_identity_id, created_at, updated_by_identity_id, updated_at
FROM tsig_managed_keys
WHERE epoch = $1 AND upstream = $2 AND name = $3;

-- name: TSIGManagedKeyExists :one
SELECT EXISTS (
    SELECT 1 FROM tsig_managed_keys
    WHERE epoch = $1 AND upstream = $2 AND name = $3
);

-- name: InsertTSIGManagedKey :one
INSERT INTO tsig_managed_keys (
    id, epoch, upstream, name, algorithm, secret, description,
    created_by_identity_id, created_at, updated_by_identity_id, updated_at
) VALUES (
    sqlc.arg('id'), sqlc.arg('epoch'), sqlc.arg('upstream'), sqlc.arg('name'),
    sqlc.arg('algorithm'), sqlc.arg('secret'), sqlc.arg('description'),
    sqlc.arg('created_by_identity_id'), COALESCE(sqlc.narg('created_at')::timestamptz, now()),
    sqlc.arg('updated_by_identity_id'), COALESCE(sqlc.narg('updated_at')::timestamptz, now())
)
RETURNING id, epoch, upstream, name, algorithm, secret, description,
          created_by_identity_id, created_at, updated_by_identity_id, updated_at;

-- name: UpdateTSIGManagedKeySecret :one
UPDATE tsig_managed_keys
SET secret = sqlc.arg('secret'),
    updated_by_identity_id = sqlc.arg('actor_identity_id'),
    updated_at = COALESCE(sqlc.narg('updated_at')::timestamptz, now())
WHERE id = sqlc.arg('id')
RETURNING id, epoch, upstream, name, algorithm, secret, description,
          created_by_identity_id, created_at, updated_by_identity_id, updated_at;

-- name: UpdateTSIGManagedKeyDescription :one
UPDATE tsig_managed_keys
SET description = sqlc.arg('description'),
    updated_by_identity_id = sqlc.arg('actor_identity_id'),
    updated_at = now()
WHERE id = sqlc.arg('id')
RETURNING id, epoch, upstream, name, algorithm, secret, description,
          created_by_identity_id, created_at, updated_by_identity_id, updated_at;

-- name: DeleteTSIGManagedKey :one
DELETE FROM tsig_managed_keys
WHERE id = $1
RETURNING id, epoch, upstream, name, algorithm, secret, description,
          created_by_identity_id, created_at, updated_by_identity_id, updated_at;

-- name: ListTSIGManagedAttachments :many
SELECT a.epoch, a.upstream, a.zone_name, a.key_id, k.name AS key_name,
       a.created_by_identity_id, a.created_at
FROM tsig_managed_attachments AS a
JOIN tsig_managed_keys AS k ON k.id = a.key_id
WHERE a.epoch = sqlc.arg('epoch') AND a.upstream = sqlc.arg('upstream')
  AND (sqlc.narg('zone_name')::text IS NULL OR a.zone_name = sqlc.narg('zone_name'))
ORDER BY a.zone_name, k.name;

-- name: InsertTSIGManagedAttachment :execrows
INSERT INTO tsig_managed_attachments (
    epoch, upstream, zone_name, key_id, created_by_identity_id, created_at
) VALUES (
    sqlc.arg('epoch'), sqlc.arg('upstream'), sqlc.arg('zone_name'), sqlc.arg('key_id'),
    sqlc.arg('created_by_identity_id'), COALESCE(sqlc.narg('created_at')::timestamptz, now())
)
ON CONFLICT DO NOTHING;

-- name: DeleteTSIGManagedAttachment :one
DELETE FROM tsig_managed_attachments
WHERE epoch = $1 AND upstream = $2 AND zone_name = $3 AND key_id = $4
RETURNING epoch, upstream, zone_name, key_id, created_by_identity_id, created_at;

-- name: LockTSIGZoneForTransaction :exec
-- The same bigint key a TSIG change holds as a session lock for the zone.
SELECT pg_advisory_xact_lock(sqlc.arg('lock_key')::bigint);

-- name: DeleteTSIGManagedAttachmentsForZone :execrows
DELETE FROM tsig_managed_attachments
WHERE upstream = sqlc.arg('upstream') AND zone_name = sqlc.arg('zone_name');
