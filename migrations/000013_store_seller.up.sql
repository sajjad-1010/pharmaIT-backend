-- Only one wholesaler can represent this storefront. Keep historical accounts intact.
CREATE TABLE store_seller (
    singleton boolean PRIMARY KEY DEFAULT TRUE CHECK (singleton),
    user_id uuid NOT NULL REFERENCES wholesalers(user_id) ON DELETE RESTRICT
);
