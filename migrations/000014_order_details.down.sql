BEGIN;
ALTER TABLE orders DROP COLUMN delivery_address;
ALTER TABLE order_items DROP COLUMN sale_unit;
ALTER TABLE wholesaler_offers DROP COLUMN sale_unit, DROP COLUMN sold_out;
COMMIT;
