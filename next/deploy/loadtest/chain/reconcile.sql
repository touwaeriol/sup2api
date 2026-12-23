-- One line per check after a level (run.sh): name|value|ok. :start is when it
-- began, :complete the client's complete answers, :gone the requests it gave up
-- on (timeout): the core reads their answers to the end and bills them, so they
-- may be successful rows too.
\set ON_ERROR_STOP on
CREATE TEMP TABLE u AS SELECT request_id, user_id, account_id, success, billing_status, total_cost
  FROM usage_logs WHERE user_id BETWEEN 900001 AND 999999 AND created_at >= :'start';
CREATE INDEX ON u (request_id); ANALYZE u;
CREATE TEMP TABLE l AS SELECT idempotency_key, user_id, delta, balance_after, id FROM balance_ledger
  WHERE user_id BETWEEN 900001 AND 999999 AND created_at >= :'start';
SELECT 'usage rows', count(*), 'info' FROM u;
SELECT 'successful usage rows minus complete answers of the client', count(*) FILTER (WHERE success) - :complete, count(*) FILTER (WHERE success) - :complete BETWEEN 0 AND :gone FROM u;
SELECT 'requests the client gave up on', :gone, 'info';
SELECT 'rows left pending or failed', count(*), count(*) = 0 FROM u WHERE billing_status IN ('pending', 'failed');
SELECT 'billed rows without exactly one ledger row', count(*), count(*) = 0 FROM
  (SELECT u.request_id FROM u LEFT JOIN l ON l.idempotency_key = 'usage:' || u.request_id
   WHERE u.billing_status = 'billed' AND u.total_cost > 0 GROUP BY 1 HAVING count(l.id) <> 1) x;
SELECT 'billed cost minus ledger', c - d, c = d FROM
  (SELECT (SELECT coalesce(sum(total_cost), 0) FROM u WHERE billing_status = 'billed') c, (SELECT coalesce(-sum(delta), 0) FROM l) d) x;
SELECT 'users whose balance is not 1000000 plus their ledger', count(*), count(*) = 0 FROM
  (SELECT b.user_id FROM user_balances b LEFT JOIN balance_ledger g USING (user_id) WHERE b.user_id BETWEEN 900001 AND 999999
   GROUP BY b.user_id, b.balance HAVING b.balance <> 1000000 + coalesce(sum(g.delta), 0)) x;
SELECT 'accounts used', count(DISTINCT account_id), 'info' FROM u;
