-- Which accounts (created by TestLoadtestChainAccounts, named lt-acct-NNNNN)
-- serve which scenario: A all of them, B :b_groups equal parts, C the first
-- :c_accounts. The last :d_accounts are apart, without a concurrency cap to
-- speak of, for D: the chain with almost no candidates to read. Re-runnable; restart the nodes afterwards (their snapshots).
\set ON_ERROR_STOP on
BEGIN;
DELETE FROM account_groups WHERE group_id = 910001 OR group_id BETWEEN 920001 AND 929999 OR group_id IN (930001, 940001);
CREATE TEMP TABLE lt ON COMMIT DROP AS
  SELECT id, row_number() OVER (ORDER BY name) - 1 AS n, count(*) OVER () - :d_accounts AS total
  FROM accounts WHERE name LIKE 'lt-acct-%' AND deleted_at IS NULL;
UPDATE accounts SET max_concurrency = CASE WHEN n < total THEN :concurrency ELSE 100000 END FROM lt WHERE lt.id = accounts.id;
INSERT INTO account_groups (account_id, group_id) SELECT id, 910001 FROM lt WHERE n < total;
INSERT INTO account_groups (account_id, group_id) SELECT id, 920001 + n * :b_groups / total FROM lt WHERE n < total;
INSERT INTO account_groups (account_id, group_id) SELECT id, 930001 FROM lt WHERE n < :c_accounts;
INSERT INTO account_groups (account_id, group_id) SELECT id, 940001 FROM lt WHERE n >= total;
COMMIT;
ANALYZE accounts; ANALYZE account_groups; ANALYZE users; ANALYZE api_keys;
SELECT CASE WHEN group_id = 910001 THEN 'A' WHEN group_id = 930001 THEN 'C' WHEN group_id = 940001 THEN 'D' ELSE 'B' END AS scenario,
       count(DISTINCT group_id) AS groups, count(*) AS accounts
FROM account_groups WHERE group_id BETWEEN 910001 AND 940001 GROUP BY 1 ORDER BY 1;
