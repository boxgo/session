-- Each entry has three keys and ten arguments:
-- op, expectation, old bytes, validity deadline, then recordWriteArgs.
-- Check the entire read set and index types before the first mutation.
local clock = redis.call('TIME')
local now = tonumber(clock[1]) * 1000 + math.floor(tonumber(clock[2]) / 1000)
for k = 1, #KEYS, 3 do
    local i = (k - 1) / 3 * 10
    for j = k + 1, k + 2 do
        local typ = redis.call('TYPE', KEYS[j]).ok
        if typ ~= 'none' and typ ~= 'zset' then return -2 end
    end
    local typ = redis.call('TYPE', KEYS[k]).ok
    if typ ~= 'none' and typ ~= 'string' then return -2 end
    local old = redis.call('GET', KEYS[k])
    local expected = ARGV[i+2]
    if expected == 'create' then
        if old or redis.call('ZSCORE',KEYS[k+1],ARGV[i+7])
            or redis.call('ZSCORE',KEYS[k+2],ARGV[i+9]) then return -1 end
    elseif expected == 'match' then
        if old ~= ARGV[i+3] then return 0 end
    elseif old then return 0 end
    local validUntil = ARGV[i+4]
    if validUntil ~= '' and tonumber(validUntil) <= now then return 0 end
    local deadline = ARGV[i+8]
    if ARGV[i+1] == 'put' and deadline ~= '' and tonumber(deadline) <= now then return 0 end
end

for k = 1, #KEYS, 3 do
    local i = (k - 1) / 3 * 10
    local op = ARGV[i+1]
    if op ~= 'check' then
        local deadline = ARGV[i+8]
        if op == 'delete' then
            redis.call('DEL', KEYS[k])
        elseif deadline == '' then
            redis.call('SET', KEYS[k], ARGV[i+5])
        else
            redis.call('SET', KEYS[k], ARGV[i+5], 'PXAT', deadline)
        end
        if deadline == '' then
            redis.call('ZREM', KEYS[k+2], ARGV[i+9])
        else
            redis.call('ZADD', KEYS[k+2], ARGV[i+10], ARGV[i+9])
        end
        redis.call('ZADD', KEYS[k+1], ARGV[i+6], ARGV[i+7])
    end
end
return 1
