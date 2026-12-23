-- Slot members by boot id, account slot sets above the cap ARGV[1], queue keys and waiters (run.sh CHAOS). KEYS is fine on a test server.
local by, over = {}, 0
for _, k in ipairs(redis.call('KEYS', 'slot:*')) do
  local m = redis.call('ZRANGE', k, 0, -1)
  for _, v in ipairs(m) do local b = string.match(v, '^[^:]+'); by[b] = (by[b] or 0) + 1 end
  if string.match(k, '^slot:account:%d+$') and #m > tonumber(ARGV[1]) then over = over + 1 end
end
local out = {'over_cap=' .. over}
for b, n in pairs(by) do out[#out + 1] = b .. '=' .. n end
local q = redis.call('KEYS', 'queue:*')
local rows = 0
for _, k in ipairs(q) do if k ~= 'queue:accounts' then rows = rows + redis.call('HLEN', k) end end
out[#out + 1] = 'queue_keys=' .. #q
out[#out + 1] = 'waiters=' .. rows
return table.concat(out, ' ')
