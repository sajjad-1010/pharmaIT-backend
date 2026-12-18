BEGIN;
DROP TABLE login_limits, phone_challenges, web_sessions;
ALTER TABLE order_items DROP COLUMN expiry_date;
ALTER TABLE wholesaler_offers DROP COLUMN currency;
COMMIT;
