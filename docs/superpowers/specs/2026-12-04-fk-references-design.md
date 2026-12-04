# Foreign-key references (reverse jump) — design

## Why

The other half of `gd`: on a `users` row, see the rows that point at it
(`orders.user_id = 42`, `audit_log.actor_id = 42`) without writing the
filter by hand.

## Decided

- Key `gr` ("go to references"), action `follow_refs`, Grid context, Data tab.
- No row counts in the picker (each would be a COUNT per referencing
  table; on Postgres an unindexed FK column means a scan).
- One metadata query on the first `gr` from a table, cached per session
  like `gd`'s. Nothing runs on ordinary browsing.
- Uses the `gd` machinery: the jump pushes a mark, `ctrl+o` comes back,
  other schemas switch first.

## Approaches

1. **A `ReferencedBy` catalog query, picker via the actions menu (chosen).**
   MySQL: `KEY_COLUMN_USAGE WHERE REFERENCED_TABLE_SCHEMA = ? AND
   REFERENCED_TABLE_NAME = ?`. Postgres: `pg_constraint WHERE confrelid =
   <oid> AND contype = 'f'`. Reuses the menu popup.
2. Scan every table's Structure to find incoming keys: one query per
   table in the schema. Far slower on large schemas; rejected.
3. A dedicated picker widget showing column lists and counts: more UI to
   build, and counts are out. Rejected.

## Behaviour

- `db.Reference{Name, Schema, Table, Columns, RefColumns}`; `Columns` are
  the referencing table's, `RefColumns` this table's, in key order.
  Sorted by schema, table, name.
- `gr` with no references: flash `nothing references <table>`. One
  reference: jump straight there. Several: menu titled
  `Rows referencing this <table>`, one item per reference labelled
  `orders.user_id` (`schema.orders.user_id` when the schema differs;
  composite as `orders(a, b)`), keys `1`–`9` for the first nine.
- The jump filters the referencing table on its columns = this row's
  `RefColumns` values. A NULL among those values: flash `<col> is NULL`.
- Same refusals as `gd` (staged edits, busy, static grid). A menu choice
  made after the grid reloaded or the cursor moved does nothing beyond a
  flash `the rows changed — press gr again`.
- A self-reference (`users.manager_id → users.id`) is listed like any other.
