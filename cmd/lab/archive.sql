-- Copies what tape.sql needs out of a public archive of Hyperliquid into ./raw:
-- Hydromancer Reservoir, licence CC BY 4.0,
-- https://huggingface.co/datasets/Hydromancer/hyperliquid-reservoir
--
--   mkdir tape && cd tape
--   duckdb -f ../cmd/lab/archive.sql    (some ten minutes; keeps 120 MB)
--   duckdb -f ../cmd/lab/tape.sql
--   go run ../cmd/lab -tape . -funding -from 2026-11-23 -to 2026-12-21
--
-- @1193 is HXMR/USDC and XMR is the perp. Every trade is there twice, once for each
-- account; crossed marks the row of the one that did not wait. Addresses are left out.

INSTALL httpfs;
LOAD httpfs;
SET TimeZone = 'UTC';
SET http_retries = 8;
.shell mkdir raw

-- One state of the archive, so that everybody reads the same files.
SET VARIABLE archive = 'https://huggingface.co/datasets/Hydromancer/hyperliquid-reservoir/resolve/07a48ec02af27c28c2927c880fed2dde40cf29c9/';
-- From the first day of HXMR to the newest of that state.
SET VARIABLE days = (SELECT list(strftime(d, '%Y-%m-%d') ORDER BY d) FROM range(DATE '2026-11-23', DATE '2026-12-21', INTERVAL 1 DAY) t(d));
CREATE MACRO files(part) AS list_transform(getvariable('days'), lambda d: getvariable('archive') || part || d || '.parquet');

COPY (
    SELECT timestamp, price, size, side, crossed, trade_id, order_id, tx_hash, direction, is_liquidation, twap_id
    FROM read_parquet(files('fills_spot/fills_spot_')) WHERE coin = '@1193'
    ORDER BY timestamp, trade_id, order_id
) TO 'raw/fills_spot.parquet' (COMPRESSION zstd);

COPY (
    SELECT timestamp, price, size, side, crossed, trade_id, order_id, tx_hash, direction, is_liquidation, twap_id
    FROM read_parquet(files('fills_perp/hyperliquid/fills_perp_hyperliquid_')) WHERE coin = 'XMR'
    ORDER BY timestamp, trade_id, order_id
) TO 'raw/fills_perp.parquet' (COMPRESSION zstd);

-- The top 20 levels of each side, once a minute.
COPY (
    SELECT coin, block_time_ms, block_number, bids, asks
    FROM read_parquet(files('orderbooks_perps/orderbooks_perps_')) WHERE coin = 'XMR'
    ORDER BY block_time_ms
) TO 'raw/books_perp.parquet' (COMPRESSION zstd);

COPY (
    SELECT coin, block_time_ms, block_number, bids, asks
    FROM read_parquet(files('orderbooks_spot/orderbooks_spot_')) WHERE coin = '@1193'
    ORDER BY block_time_ms
) TO 'raw/books_spot.parquet' (COMPRESSION zstd);

COPY (
    SELECT minute, coin, open, high, low, close, volume
    FROM read_parquet(files('candles_1m/candles_1m_')) WHERE coin IN ('@1193', 'XMR')
    ORDER BY coin, minute
) TO 'raw/candles_1m.parquet' (COMPRESSION zstd);
