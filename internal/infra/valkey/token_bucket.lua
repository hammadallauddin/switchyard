-- A token bucket per team, refilled continuously at rate tokens a second up
-- to burst. Runs atomically in Valkey, so replicas share one bucket.
-- KEYS[1]: the bucket. ARGV: rate (tokens/s), burst, now (unix ms).
-- Returns {allowed (1 or 0), wait in ms until a token is free}.
local rate = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local now = tonumber(ARGV[3])

local state = redis.call('HMGET', KEYS[1], 'tokens', 'updated_ms')
local tokens = tonumber(state[1])
local updated = tonumber(state[2])
if tokens == nil or updated == nil then
  tokens, updated = burst, now
end

tokens = math.min(burst, tokens + math.max(0, now - updated) * rate / 1000)
local allowed, wait = 0, 0
if tokens >= 1 then
  tokens = tokens - 1
  allowed = 1
else
  wait = math.ceil((1 - tokens) * 1000 / rate)
end

redis.call('HSET', KEYS[1], 'tokens', tostring(tokens), 'updated_ms', now)
-- A full bucket is the same as no bucket, so let idle ones expire.
redis.call('PEXPIRE', KEYS[1], math.max(1000, math.ceil(2 * burst * 1000 / rate)))
return {allowed, wait}
