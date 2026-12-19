BEGIN;
ALTER TABLE wholesaler_offers
    ADD COLUMN sale_unit text NOT NULL DEFAULT '',
    ADD COLUMN sold_out boolean NOT NULL DEFAULT false;
ALTER TABLE order_items ADD COLUMN sale_unit text NOT NULL DEFAULT '';
ALTER TABLE orders ADD COLUMN delivery_address text NOT NULL DEFAULT '';
COMMIT;
