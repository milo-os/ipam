-- 010: remember where a NextFit pool gives its next block.
--
-- WHY
--
-- A FirstFit claim gets the lowest free block. Every delete lowers the search
-- floor to the freed block, so the next claim gets the freed block
-- (milo-os/ipam#241). Records outside the service can still name a freed
-- address. A NextFit pool gives out the block after the last one it gave. It
-- wraps at the end of its range, so a freed block goes back into use last.
-- This table holds that position.
--
-- ONE ROW PER POOL AND ADDRESS SPACE
--
-- The key is the key of ipam_pool_search_floor, for the same reason: a shared
-- pool serves many address spaces, and they fill independently.
--
-- STATE, NOT A CACHE
--
-- The floor is a cache, and every delete lowers it. The position is state: a
-- delete must not move it, and a lost position changes the order. So no
-- trigger writes this table. Only a NextFit claim that searched writes its
-- row, under the pool's lock, in the claim's transaction.
--
-- Any value is safe. The search wraps, so a wrong position changes which free
-- block a claim gets, never whether it gets one.
--
-- No row means no NextFit claim has searched the space yet. The search then
-- starts just after the highest claim of the space, so the table needs no
-- backfill.

-- +goose Up
--
-- The foreign key takes a SHARE ROW EXCLUSIVE lock on ipam_objects. Behind an
-- open writer, that lock waits, and every later writer waits behind it. So
-- the migration stops after 5 seconds instead. The migrate init container then
-- fails, and Kubernetes runs it again. SET LOCAL ends with goose's transaction.
SET LOCAL lock_timeout = '5s';

CREATE TABLE IF NOT EXISTS ipam_pool_next_address (
    -- ON DELETE CASCADE: a later pool with the same key starts with no
    -- position.
    pool_key     TEXT NOT NULL REFERENCES ipam_objects(key) ON DELETE CASCADE,
    scope_digest TEXT NOT NULL,
    next_address INET NOT NULL,
    updated_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (pool_key, scope_digest)
);

COMMENT ON TABLE ipam_pool_next_address IS
    'Per NextFit pool and address space: the address its next search starts '
    'from.';

-- +goose Down
--
-- Dropping the table loses every position. Never drop it while a replica of
-- this version or a later one runs. Each claim that searches reads the table
-- before IPAM knows the pool's strategy. Without the table, each such claim
-- fails, on every pool. First set each NextFit pool back to FirstFit, and roll
-- every replica back. An earlier version does not read the table.
DROP TABLE IF EXISTS ipam_pool_next_address;
