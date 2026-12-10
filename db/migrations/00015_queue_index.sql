-- The reviewer's queue reads queued withdrawals oldest-asked first. With this index it reads them
-- in order and stops after a page, instead of sorting every queued case (found by the 10x load test).

-- +goose Up
CREATE INDEX withdrawals_customer_requested ON withdrawals (customer_requested_at, id);

-- +goose Down
DROP INDEX withdrawals_customer_requested;
