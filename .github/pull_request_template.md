## What

<!-- One Linear task per pull request: GOO-… and what it builds, in a few lines. -->

## Choices to confirm

<!-- What you decided that the contract or the plan did not settle. "None" if none. -->

## Tests

<!-- Which tests prove the task's "done when". -->

## Checklist

From `docs/BACKEND-PLAN.md` §3.2. Strike out a line that does not apply.

- [ ] **Contract first:** every endpoint is in `contract/openapi.yaml`; a new one leaves `notBuiltYet`.
- [ ] **Migrations** run up and down on a clean database; none that reached an installation is edited.
- [ ] **The branch:** every table carries `branch_id`, every query filters by it, and the handler calls `access.RequireBranch`.
- [ ] **Who may call it** is on the route, and tested for each role and for another branch.
- [ ] **The audit entry** is written in the change's transaction, and the route is in `TestSettingUpACafe`.
- [ ] **Money in cents**, VAT inside the price, nothing deleted.
- [ ] **Time from `platform/clock`**, in UTC.
- [ ] **Errors** are returned, never written; each new code is in the contract.
- [ ] **Logs** carry IDs only: no names, receipt references, PINs or tokens.
- [ ] **`ci/check.sh`** ends with "All checks pass".
- [ ] **One review**, then `main`.
