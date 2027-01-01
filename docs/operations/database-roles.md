# PostgreSQL roles

DANS uses separate PostgreSQL login roles:

- The DDL role owns the DANS database and schema. Only offline `dans db migrate` maintenance uses it.
- The runtime role is used by API instances and the bootstrap, recovery, and restore-finalization data-maintenance commands. It can read authorization state, perform the documented lifecycle writes, append audit events, remove direct group memberships, create/delete browser sessions, switch TSIG and AXFR source modes, maintain managed keys, source groups, attachments and ownership, and maintain rebuildable browsing state. It cannot change the migration ledger, modify or delete audit events, hard-delete other durable resources, or create schema objects.

Create the database and schema with the DDL role as owner. Do not grant the runtime role membership in the DDL role, schema ownership, `CREATE` on the database/schema, or any PostgreSQL superuser capability. Revoke `PUBLIC` access according to the deployment's database policy.

After running migrations with the DDL credential, apply the checked-in runtime grant matrix with `psql`:

```sh
psql "$DDL_DATABASE_URL" \
  --set=database_name=dans \
  --set=schema_name=public \
  --set=runtime_role=dans_runtime \
  --file=internal/database/privileges/runtime.sql
```

All three identifiers are explicit and are quoted by `psql`; substitute the deployment's actual database, schema, and runtime-role names. Reapply the grant file after each forward migration so new objects receive only reviewed privileges.

The API runtime checks `schema_migrations` but never creates or updates it. A migration attempted with the runtime credential must fail. PostgreSQL 16, 17, and 18 current minor releases are the supported server versions.

Browser sessions intentionally allow `SELECT`, `INSERT`, and `DELETE`, with no runtime `UPDATE`: their original-token association and absolute expiry cannot be extended in place. Browsing tables allow data maintenance, including deletion of obsolete staged generations. Managed TSIG tables are described below. The grant script resets both PUBLIC and runtime-role privileges before granting these capabilities. These exceptions do not expand the runtime role's rights on the migration ledger, identity/token policy, or append-only audit history.

TSIG state follows the deployment-wide TSIG mode ([ADR-0015](../adr/0015-store-tsig-secrets-in-managed-mode.md)):

| Table | Runtime privileges | Notes |
| --- | --- | --- |
| `tsig_mode` | `SELECT`; `UPDATE` of `mode`, `epoch`, `changed_by_identity_id`, `changed_at` | One row created by the migration. The runtime role can neither insert nor delete it. |
| `tsig_managed_keys` | `SELECT`, `INSERT`, `UPDATE`, `DELETE` | Holds managed key names, algorithms, descriptions, and **plaintext TSIG secrets**. Updated in place on rotation and description changes; hard-deleted on key deletion and when a new epoch starts. |
| `tsig_managed_attachments` | `SELECT`, `INSERT`, `DELETE` | Zone transfer-key attachments. Hard-deleted on detach and when a new epoch starts. |
| `axfr_mode` | `SELECT`; `UPDATE` of `mode`, `epoch`, `changed_by_identity_id`, `changed_at` | Singleton independent of TSIG. |
| `axfr_source_groups` | `SELECT`, `INSERT`, `UPDATE`, `DELETE` | Reusable definitions survive a new mode period. |
| `axfr_attachments`, `axfr_owned_sources` | `SELECT`, `INSERT`, `DELETE` | Zone links and owned entries, including pending removals. |

Because `tsig_managed_keys` holds live transfer secrets once the mode has been turned on, and keeps them while it is off until the next turn-on deletes them, restrict who can read the runtime and DDL roles' data, database backups, and restore copies accordingly.
