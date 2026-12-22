-- Changes an existing month's counter by a delta (settling a reservation).
-- A missing counter is left alone: the next reservation seeds it from the
-- ledger, which already holds this spend.
-- KEYS[1]: the month's counter. ARGV: delta.
if redis.call('EXISTS', KEYS[1]) == 1 then
  return redis.call('INCRBY', KEYS[1], ARGV[1])
end
return 0
