-- Demo database for the synthetic checkout application. Fabricated data only.
CREATE TABLE products (
    id          TEXT PRIMARY KEY,
    name        TEXT NOT NULL,
    price_cents INTEGER NOT NULL CHECK (price_cents > 0),
    stock       INTEGER NOT NULL CHECK (stock >= 0)
);

CREATE TABLE payments (
    id           UUID PRIMARY KEY,
    user_id      TEXT NOT NULL,
    product_id   TEXT NOT NULL REFERENCES products (id),
    amount_cents INTEGER NOT NULL,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX payments_created_at_idx ON payments (created_at);

-- Stock is large and never decremented, so the demo can run indefinitely.
-- p-out-of-stock exists to exercise the 409 path.
INSERT INTO products (id, name, price_cents, stock) VALUES
    ('p-keyboard',     'Mechanical keyboard', 8900, 1000000),
    ('p-mouse',        'Wireless mouse',      2900, 1000000),
    ('p-monitor',      '27-inch monitor',    24900, 1000000),
    ('p-headphones',   'Headphones',          5900, 1000000),
    ('p-webcam',       'Webcam',              4900, 1000000),
    ('p-out-of-stock', 'Limited edition mug', 1500, 0);
