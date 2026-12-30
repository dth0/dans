---
status: extended by ADR-0015
---

# Serialize DANS TSIG changes with advisory locks

ADR-0009 keeps request locks out of DANS, so concurrent DNS changes keep PowerDNS's last-successful-write behavior. DANS TSIG attach, detach, and delete are different: each reads PowerDNS state, decides, and then writes, so two DANS requests can interleave. One detach can silently undo another, and a delete can remove a key that a concurrent attach is about to reference. Key creation, description changes, and orphan-description removal also write a description based on what PowerDNS reported, so a delete's outcome could remove the description of a key recreated in between. These operations therefore take PostgreSQL session advisory locks that every API instance shares. An attach holds the key and then the zone, a detach holds the zone, and a delete holds the key from its reference scan through its deletion. Creation, description changes, and orphan-description removal hold the key from their upstream request through their description write. This is the only exception to ADR-0009: authorization still uses one snapshot, audit intent still commits before the upstream call, and no transaction stays open across it.

A locked change holds one pooled connection for its whole duration and makes every database call on it, so waiting requests cannot starve it of connections. A wait ends at `database_lock_timeout`, and DANS then returns `503` without contacting PowerDNS instead of queueing. The locks cover only these DANS operations. The PowerDNS-compatible routes and direct PowerDNS writes take no lock and keep last-write-wins behavior.
