-- Reserves spend against a monthly limit, atomically across replicas.
-- KEYS[1]: the month's counter. ARGV: amount, limit, expiry (seconds).
-- Returns {outcome, total}: outcome 0 reserved (total after), 1 denied
-- (total now), 2 missing (the counter must be seeded first).
local total = redis.call('GET', KEYS[1])
if not total then
  return {2, 0}
end
local amount, limit = tonumber(ARGV[1]), tonumber(ARGV[2])
total = tonumber(total)
if total + amount > limit then
  return {1, total}
end
total = redis.call('INCRBY', KEYS[1], amount)
redis.call('EXPIRE', KEYS[1], ARGV[3])
return {0, total}
