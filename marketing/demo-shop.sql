-- A small, fake online shop for demos and marketing screenshots: customers,
-- products, orders and their line items over the last 180 days. Every name
-- and address is generated; nothing here is real. Deterministic (setseed),
-- so a re-seed draws the same shop.
--
--   createdb demo_shop && psql demo_shop -f marketing/demo-shop.sql

DROP TABLE IF EXISTS order_items, orders, products, customers;

CREATE TABLE customers (
    id bigserial PRIMARY KEY,
    name text NOT NULL,
    email text NOT NULL UNIQUE,
    country text NOT NULL,
    created_at timestamptz NOT NULL
);

CREATE TABLE products (
    id bigserial PRIMARY KEY,
    name text NOT NULL,
    category text NOT NULL,
    price_cents integer NOT NULL CHECK (price_cents > 0),
    stock integer NOT NULL CHECK (stock >= 0)
);

CREATE TABLE orders (
    id bigserial PRIMARY KEY,
    customer_id bigint NOT NULL REFERENCES customers(id),
    status text NOT NULL CHECK (status IN ('pending', 'paid', 'shipped', 'refunded')),
    created_at timestamptz NOT NULL,
    paid_at timestamptz
);

CREATE TABLE order_items (
    id bigserial PRIMARY KEY,
    order_id bigint NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
    product_id bigint NOT NULL REFERENCES products(id),
    quantity integer NOT NULL CHECK (quantity > 0),
    unit_price_cents integer NOT NULL
);

CREATE INDEX ON orders (customer_id);
CREATE INDEX ON orders (created_at);
CREATE INDEX ON order_items (order_id);

SELECT setseed(0.42);

INSERT INTO products (name, category, price_cents, stock) VALUES
    ('Pour-over kettle', 'Brewing', 4800, 34),
    ('Ceramic dripper', 'Brewing', 2600, 61),
    ('Burr grinder', 'Brewing', 13900, 12),
    ('Paper filters (100)', 'Brewing', 700, 240),
    ('Ethiopia Guji, 250g', 'Coffee', 1650, 88),
    ('Colombia Huila, 250g', 'Coffee', 1500, 104),
    ('House espresso, 1kg', 'Coffee', 3900, 41),
    ('Decaf Peru, 250g', 'Coffee', 1550, 3),
    ('Stoneware mug', 'Cups', 1800, 75),
    ('Double-wall glass', 'Cups', 2200, 0),
    ('Travel tumbler', 'Cups', 2900, 27),
    ('Gift card', 'Gifts', 2500, 999);

WITH first AS (SELECT unnest(ARRAY['Aarav','Maya','Lucas','Priya','Noah','Sofia','Kenji','Amara','Liam','Zara',
                                   'Mateo','Ananya','Ethan','Leila','Oskar','Chloe','Rohan','Ines','Felix','Hana']) AS f),
     last AS (SELECT unnest(ARRAY['Sharma','Garcia','Müller','Okafor','Tanaka','Rossi','Novak','Silva',
                                  'Kowalski','Nguyen','Iyer','Larsen','Dubois','Haddad','Kim']) AS l),
     people AS (SELECT f, l, row_number() OVER (ORDER BY random()) AS n FROM first, last)
INSERT INTO customers (name, email, country, created_at)
SELECT f || ' ' || l,
       lower(f) || '.' || lower(replace(l, 'ü', 'u')) || n || '@example.com',
       (ARRAY['India','United States','Germany','United Kingdom','Japan','Brazil','France','Canada'])[1 + floor(random() * 8)::int],
       now() - (random() * 365 || ' days')::interval
FROM people
WHERE n <= 240;

INSERT INTO orders (customer_id, status, created_at)
SELECT 1 + floor(random() * 240)::bigint,
       'pending',
       now() - (power(random(), 1.4) * 180 || ' days')::interval - (random() * 24 || ' hours')::interval
FROM generate_series(1, 1800);

UPDATE orders SET status = CASE
        WHEN r < 0.05 THEN 'refunded'
        WHEN created_at > now() - interval '2 days' AND r < 0.5 THEN 'paid'
        WHEN created_at > now() - interval '3 days' AND r < 0.75 THEN 'pending'
        WHEN r < 0.08 THEN 'pending'
        ELSE 'shipped' END
FROM (SELECT id AS oid, random() AS r FROM orders) x
WHERE orders.id = x.oid;
UPDATE orders SET paid_at = created_at + (random() * 30 || ' minutes')::interval WHERE status <> 'pending';

INSERT INTO order_items (order_id, product_id, quantity, unit_price_cents)
SELECT o.id, p.id, 1 + floor(random() * 2.2)::int, p.price_cents
FROM orders o
CROSS JOIN LATERAL (
    SELECT id, price_cents FROM products
    WHERE o.id > 0
    ORDER BY random()
    LIMIT 1 + floor(random() * 3)::int
) p;
