-- name: GetAXFRMode :one
SELECT * FROM axfr_mode WHERE singleton;

-- name: SetAXFRMode :one
UPDATE axfr_mode SET mode = $1, epoch = epoch + CASE WHEN $1 = 'on' THEN 1 ELSE 0 END,
    changed_by_identity_id = $2, changed_at = now()
WHERE singleton RETURNING *;

-- name: ClearOldAXFRAttachments :execrows
DELETE FROM axfr_attachments WHERE epoch < $1;

-- name: ClearOldAXFROwnership :execrows
DELETE FROM axfr_owned_sources WHERE epoch < $1;

-- name: CreateAXFRGroup :one
INSERT INTO axfr_source_groups (id, upstream, name, description, sources, auto_ns, created_by_identity_id, updated_by_identity_id)
VALUES ($1, $2, $3, $4, $5, $6, $7, $7) RETURNING *;

-- name: UpdateAXFRGroup :one
UPDATE axfr_source_groups
SET name = $1, description = $2, sources = $3, auto_ns = $4, updated_by_identity_id = $5,
    updated_at = now(), revision = revision + 1
WHERE upstream = $6 AND id = $7 AND revision = $8 RETURNING *;

-- name: DeleteAXFRGroup :execrows
DELETE FROM axfr_source_groups WHERE upstream = $1 AND id = $2;

-- name: GetAXFRGroup :one
SELECT * FROM axfr_source_groups WHERE upstream = $1 AND id = $2;

-- name: ListAXFRGroups :many
SELECT * FROM axfr_source_groups
WHERE upstream = $1 AND name > sqlc.arg(after_name)::text AND starts_with(name, sqlc.arg(prefix)::text)
ORDER BY name LIMIT sqlc.arg(page_size)::int;

-- name: AXFRGroupUsage :many
SELECT zone_name FROM axfr_attachments
WHERE epoch = $1 AND upstream = $2 AND group_id = $3 AND zone_name > sqlc.arg(after_zone)::text
ORDER BY zone_name LIMIT sqlc.arg(page_size)::int;

-- name: GetAXFRZoneGroups :many
SELECT g.* FROM axfr_source_groups g JOIN axfr_attachments a ON a.group_id = g.id AND a.upstream = g.upstream
WHERE a.epoch = $1 AND a.upstream = $2 AND a.zone_name = $3 ORDER BY g.name;

-- name: ListAXFRZones :many
SELECT a.zone_name FROM axfr_attachments a WHERE a.epoch = $1 AND a.upstream = $2
UNION
SELECT a.zone_name FROM axfr_owned_sources a WHERE a.epoch = $1 AND a.upstream = $2
ORDER BY zone_name;

-- name: AttachAXFRGroup :execrows
INSERT INTO axfr_attachments (epoch, upstream, zone_name, group_id, created_by_identity_id)
VALUES ($1, $2, $3, $4, $5) ON CONFLICT DO NOTHING;

-- name: DetachAXFRGroup :execrows
DELETE FROM axfr_attachments WHERE epoch = $1 AND upstream = $2 AND zone_name = $3 AND group_id = $4;

-- name: GetAXFROwnership :many
SELECT * FROM axfr_owned_sources WHERE epoch = $1 AND upstream = $2 AND zone_name = $3 ORDER BY source;

-- name: OwnAXFRSource :exec
INSERT INTO axfr_owned_sources (epoch, upstream, zone_name, source, raw_value)
VALUES ($1, $2, $3, $4, $5);

-- name: ReleaseAXFRSource :exec
DELETE FROM axfr_owned_sources WHERE epoch = $1 AND upstream = $2 AND zone_name = $3 AND source = $4;

-- name: ForgetAXFRAttachments :execrows
DELETE FROM axfr_attachments WHERE upstream = $1 AND zone_name = $2;

-- name: ForgetAXFROwnership :execrows
DELETE FROM axfr_owned_sources WHERE upstream = $1 AND zone_name = $2;
