-- +goose Up

-- Who closed a visit: the person whose payment settled it, or the manager
-- who closed it unpaid. The waiter app's "My day" counts the tables a
-- waiter settled. NULL while it is open, and for visits closed before this.
ALTER TABLE table_visits ADD COLUMN closed_by uuid REFERENCES staff (id);

-- +goose Down

ALTER TABLE table_visits DROP COLUMN closed_by;
