-- +goose Up
-- A visit whose client vanished would otherwise keep its rows locked and block every visit to the site.
ALTER ROLE counter_api SET idle_in_transaction_session_timeout = '5s';

-- +goose Down
ALTER ROLE counter_api RESET idle_in_transaction_session_timeout;
