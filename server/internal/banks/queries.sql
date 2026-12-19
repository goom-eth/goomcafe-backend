-- name: BranchExists :one
SELECT EXISTS (SELECT 1 FROM branches WHERE id = $1);

-- name: BranchesFound :many
-- Which of these branches exist, of any state.
SELECT id FROM branches WHERE id = ANY (@ids::uuid[]);

-- name: AllBanks :many
-- Goom Verify's banks, in its order, and whether the caller's branch or the
-- cafe has an account at each; for the owner, who has no branch, any account.
SELECT b.code, b.name, b.down,
       EXISTS (SELECT 1
               FROM bank_accounts a
               WHERE a.bank = b.code
                 AND (a.branch_id IS NULL OR sqlc.narg(branch_id)::uuid IS NULL
                      OR a.branch_id = sqlc.narg(branch_id)::uuid)) AS ours
FROM banks b
ORDER BY b.position;

-- name: Tiles :many
-- Goom Verify's banks, in its order, and whether the branch or the cafe has
-- an account at each.
SELECT b.code, b.name, b.kind, b.down,
       EXISTS (SELECT 1
               FROM bank_accounts a
               WHERE a.bank = b.code
                 AND (a.branch_id IS NULL OR a.branch_id = @branch_id::uuid)) AS ours
FROM banks b
ORDER BY b.position;

-- name: BankCodes :many
SELECT code FROM banks;

-- name: HeardAt :one
SELECT heard_at FROM banks_heard;

-- name: ForgetBanks :exec
DELETE FROM banks;

-- name: AddBank :exec
INSERT INTO banks (code, name, kind, down, position) VALUES ($1, $2, $3, $4, $5);

-- name: Heard :exec
INSERT INTO banks_heard (heard_at) VALUES (@at)
ON CONFLICT (one) DO UPDATE SET heard_at = excluded.heard_at;

-- name: Accounts :many
SELECT branch_id, bank, number FROM bank_accounts ORDER BY position;

-- name: AccountList :one
SELECT * FROM bank_account_list;

-- name: LockAccountList :one
SELECT * FROM bank_account_list FOR UPDATE;

-- name: ForgetAccounts :exec
DELETE FROM bank_accounts;

-- name: AddAccount :exec
INSERT INTO bank_accounts (position, branch_id, bank, number) VALUES ($1, $2, $3, $4);

-- name: AccountsChanged :exec
UPDATE bank_account_list SET version = version + 1, changed_at = @at, changed_by = @by;

-- name: AccountsSent :exec
-- Goom Verify holds this version. An older one, sent late, changes nothing.
UPDATE bank_account_list SET sent_version = @version, sent_at = @at WHERE sent_version < @version;

-- name: ActiveBranchIDs :many
-- The branches switched on: their guests are told when the accounts change.
SELECT id FROM branches WHERE active ORDER BY id;
