-- How requests that found their account full ended (run.sh), from the nodes'
-- log lines in :csv (request id, account, outcome, waited ms, ahead at the
-- start) and the usage rows since :start. One line per fact: name|value...
\set ON_ERROR_STOP on
CREATE TEMP TABLE w (rid text, account bigint, outcome text, ms numeric, ahead int);
\copy w FROM pstdin WITH (FORMAT csv)
CREATE INDEX ON w (rid);
CREATE TEMP TABLE u AS SELECT request_id, client_request_id c, account_id, success, status_code, error_type, sticky_hit, latency_ms, created_at
  FROM usage_logs WHERE user_id BETWEEN 900001 AND 999999 AND created_at >= :'start';
CREATE INDEX ON u (request_id); ANALYZE w; ANALYZE u;
SELECT 'wait', outcome, count(*), percentile_disc(ARRAY[0.5, 0.9, 0.99, 1]) WITHIN GROUP (ORDER BY ms), max(ahead) FROM w GROUP BY outcome ORDER BY 3 DESC;
SELECT 'granted wait histogram', b, count(*) FROM (SELECT CASE WHEN ms < 200 THEN '1 <0.2s' WHEN ms < 1000 THEN '2 0.2-1s' WHEN ms < 5000 THEN '3 1-5s'
    WHEN ms < 15000 THEN '4 5-15s' WHEN ms < 30000 THEN '5 15-30s' WHEN ms < 60000 THEN '6 30-60s' ELSE '7 60-120s' END b FROM w WHERE outcome = 'granted') x GROUP BY b ORDER BY b;
SELECT 'status by wait', u.status_code, coalesce(w.outcome, 'no wait'), count(*) FROM u LEFT JOIN w ON w.rid = u.request_id GROUP BY 2, 3 ORDER BY 4 DESC;
SELECT 'refused without a wait: latency ms p50 p99 max', count(*), percentile_disc(ARRAY[0.5, 0.99, 1]) WITHIN GROUP (ORDER BY latency_ms)
  FROM u LEFT JOIN w ON w.rid = u.request_id WHERE u.status_code = 429 AND w.rid IS NULL;
SELECT 'granted a wait but served by another account', count(*) FROM w JOIN u ON w.rid = u.request_id WHERE w.outcome = 'granted' AND u.success AND u.account_id <> w.account;
-- A session (client_request_id s<session>.<visit>) keeps one account as long as nothing but room keeps it off it.
SELECT 'sessions served by more than one account', count(*) FROM (SELECT split_part(c, '.', 1) FROM u WHERE success AND c LIKE 's%' GROUP BY 1 HAVING count(DISTINCT account_id) > 1) x;
SELECT 'sessions served', count(DISTINCT split_part(c, '.', 1)) FROM u WHERE success AND c LIKE 's%';
