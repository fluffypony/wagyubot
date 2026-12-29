-- Makes trades.csv and perp.csv of a tape folder from ./raw, which archive.sql fills.
-- The third file of the folder, funding.csv, comes from the lab: see archive.sql.
-- The data is Hydromancer Reservoir's, licence CC BY 4.0, changed as follows.

SET TimeZone = 'UTC';

-- One row for every fill of the order that did not wait: Unix ms, price, size, and 1 when
-- it bought or -1 when it sold. An order that met several resting orders keeps a row for
-- each, from the best price on. Spot Dust Conversion is the exchange sweeping up crumbs:
-- it is no trade and is in no candle.
COPY (
    SELECT epoch_ms(timestamp), price::DECIMAL(12, 3), size::DECIMAL(16, 5), if(side = 'buy', 1, -1)
    FROM 'raw/fills_spot.parquet'
    WHERE crossed AND direction <> 'Spot Dust Conversion'
    ORDER BY timestamp, order_id, if(side = 'buy', price, -price), trade_id
) TO 'trades.csv' (HEADER false);

-- perp.csv has the middle price of the XMR perp at the end of every second, as far as
-- anybody could know it then. It is seen in two ways: in the book, which the archive has
-- once a minute, and in the trades. A sale met the best bid and a purchase the best ask, so
-- the middle is between the last of each. When the last second had only one of them, the
-- middle is half a spread away, and the spread is that of the last book before.
CREATE TEMP TABLE books AS
SELECT block_time_ms AS ms, bids[1].px::DOUBLE AS bid, asks[1].px::DOUBLE AS ask
FROM 'raw/books_perp.parquet';

CREATE TEMP TABLE seen AS
WITH trades AS (
    SELECT epoch_ms(timestamp) AS ms, if(side = 'buy', 1, -1) AS side, price::DOUBLE AS px, order_id
    FROM 'raw/fills_perp.parquet'
    WHERE crossed
), sides AS (
    -- Of the purchases of one moment, or its sales, the last order's furthest price.
    SELECT ms, side, max(order_id) AS last, arg_max(px, (order_id, side * px)) AS px
    FROM trades
    GROUP BY ms, side
), traded AS (
    SELECT t.ms, arg_max(if(t.ms - o.ms <= 1000, (t.px + o.px) / 2, t.px - t.side * (b.ask - b.bid) / 2), t.last) AS mid
    FROM sides t
    ASOF LEFT JOIN sides o ON o.side = -t.side AND t.ms >= o.ms
    ASOF JOIN books b ON t.ms > b.ms
    GROUP BY t.ms
)
-- A book shows the moment after its trades.
SELECT ms, coalesce((bid + ask) / 2, mid) AS mid
FROM traded FULL JOIN books USING (ms);

-- A table of its own: DuckDB must know how many seconds there are, or it compares every
-- one with everything that was seen.
CREATE TEMP TABLE seconds AS
SELECT s, s * 1000 + 999 AS ends
FROM (SELECT unnest(range(min(ms) // 1000, (max(ms) // 86400000 + 1) * 86400)) AS s FROM seen);

-- The last that was seen before the second ended.
CREATE TEMP TABLE perp AS
SELECT s, mid
FROM seconds ASOF JOIN seen ON seconds.ends >= seen.ms;

COPY (SELECT s, printf('%.4f', mid) FROM perp ORDER BY s) TO 'perp.csv' (HEADER false);

-- How far the price of the second before a book was from that book, in bps.
WITH errors AS (
    SELECT make_timestamp(b.ms * 1000)::DATE AS day, abs(p.mid / ((b.bid + b.ask) / 2) - 1) * 1e4 AS bps
    FROM books b JOIN perp p ON p.s = b.ms // 1000 - 1
)
SELECT coalesce(day::VARCHAR, 'all') AS day, count(*) AS books,
    round(quantile_cont(bps, 0.5), 2) AS middle, round(quantile_cont(bps, 0.95), 2) AS p95,
    round(quantile_cont(bps, 0.99), 2) AS p99
FROM errors
GROUP BY GROUPING SETS ((day), ())
ORDER BY day;
