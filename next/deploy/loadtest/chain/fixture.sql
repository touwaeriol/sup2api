-- Groups, users and API keys of the full-chain load test (fixture.sh), on the
-- test database only. Ids far above the normal ranges:
--   groups  910001 (scenario A), 920001..920000+:b_groups (B), 930001 (C), 940001 (D)
--   users   900001..900000+:users, each with one key per scenario:
--           sk-s2a-lt{a|b|c|d}0...0NNNNNN, ids 91NNNNNN .. 94NNNNNN
\set ON_ERROR_STOP on
BEGIN;
INSERT INTO groups (id, name) VALUES (910001, 'lt-a'), (930001, 'lt-c'), (940001, 'lt-d') ON CONFLICT (id) DO NOTHING;
INSERT INTO groups (id, name) SELECT 920000 + g, 'lt-b-' || g FROM generate_series(1, :b_groups) g ON CONFLICT (id) DO NOTHING;

INSERT INTO users (id, email, password_hash, max_concurrency)
SELECT 900000 + u, 'lt' || u || '@loadtest.invalid', '!', 100000 FROM generate_series(1, :users) u ON CONFLICT (id) DO NOTHING;
INSERT INTO user_balances (user_id, balance) SELECT 900000 + u, 1000000 FROM generate_series(1, :users) u ON CONFLICT (user_id) DO NOTHING;

-- The role a registered user gets: the gateway asks for gateway:use.
INSERT INTO casbin_rule (ptype, v0, v1)
SELECT 'g', 'u:' || (900000 + u), 'r:user' FROM generate_series(1, :users) u ON CONFLICT DO NOTHING;

INSERT INTO api_keys (id, user_id, group_id, name, key_prefix, key_hash)
SELECT s.base * 1000000 + u, 900000 + u,
       CASE s.name WHEN 'a' THEN 910001 WHEN 'b' THEN 920001 + (u - 1) % :b_groups WHEN 'c' THEN 930001 ELSE 940001 END,
       'lt-' || s.name, 'sk-s2a-lt' || s.name,
       encode(sha256(convert_to('sk-s2a-lt' || s.name || lpad(u::text, 37, '0'), 'UTF8')), 'hex')
FROM generate_series(1, :users) u, (VALUES ('a', 91), ('b', 92), ('c', 93), ('d', 94)) s(name, base)
ON CONFLICT (id) DO NOTHING;
COMMIT;
