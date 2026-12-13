package redismcp

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"
)

func toInt(v int64, err error) (intOut, error)  { return intOut{Value: v}, err }
func toBool(v bool, err error) (boolOut, error) { return boolOut{Value: v}, err }

func addStrings(s *mcp.Server, rdb redis.Cmdable) {
	add(s, "get", "GET: read a string value.", reads, func(ctx context.Context, in keyIn) (valueOut, error) {
		n, err := rdb.StrLen(ctx, in.Key).Result()
		if err != nil {
			return valueOut{}, err
		}
		if n > maxValueBytes {
			return valueOut{}, fmt.Errorf("the value is %d bytes, over the limit of %d", n, maxValueBytes)
		}
		return oneValue(rdb.Get(ctx, in.Key).Result())
	})
	add(s, "set", "SET: write a string value, replacing what the key held.", overwrites, func(ctx context.Context, in setIn) (boolOut, error) {
		return set(ctx, rdb, in)
	})
	add(s, "del", "DEL: delete keys, returning how many existed.", overwrites, func(ctx context.Context, in keysIn) (intOut, error) {
		if err := some(len(in.Keys), "keys"); err != nil {
			return intOut{}, err
		}
		return toInt(rdb.Del(ctx, in.Keys...).Result())
	})
	add(s, "exists", "EXISTS: count how many of the keys exist.", reads, func(ctx context.Context, in keysIn) (intOut, error) {
		if err := some(len(in.Keys), "keys"); err != nil {
			return intOut{}, err
		}
		return toInt(rdb.Exists(ctx, in.Keys...).Result())
	})
	add(s, "expire", "EXPIRE: delete the key after a number of seconds.", overwrites, func(ctx context.Context, in expireIn) (boolOut, error) {
		if in.Seconds <= 0 {
			return boolOut{}, errors.New("seconds must be above zero: use del to delete now")
		}
		return toBool(rdb.Expire(ctx, in.Key, time.Duration(in.Seconds)*time.Second).Result())
	})
	add(s, "ttl", "TTL: seconds left to live, -1 for no expiry, -2 for no key.", reads, func(ctx context.Context, in keyIn) (intOut, error) {
		d, err := rdb.TTL(ctx, in.Key).Result()
		if d < 0 {
			// go-redis passes the two sentinels through as raw nanoseconds.
			return intOut{Value: int64(d)}, err
		}
		return intOut{Value: int64(d / time.Second)}, err
	})
	add(s, "persist", "PERSIST: remove the key's expiry.", adds, func(ctx context.Context, in keyIn) (boolOut, error) {
		return toBool(rdb.Persist(ctx, in.Key).Result())
	})
	add(s, "incr", "INCR: add one to an integer value.", adds, func(ctx context.Context, in keyIn) (intOut, error) {
		return toInt(rdb.Incr(ctx, in.Key).Result())
	})
	add(s, "incrby", "INCRBY: add to an integer value.", adds, func(ctx context.Context, in incrByIn) (intOut, error) {
		return toInt(rdb.IncrBy(ctx, in.Key, in.Increment).Result())
	})
	add(s, "decr", "DECR: subtract one from an integer value.", adds, func(ctx context.Context, in keyIn) (intOut, error) {
		return toInt(rdb.Decr(ctx, in.Key).Result())
	})
	add(s, "decrby", "DECRBY: subtract from an integer value.", adds, func(ctx context.Context, in decrByIn) (intOut, error) {
		return toInt(rdb.DecrBy(ctx, in.Key, in.Decrement).Result())
	})
	add(s, "scan", "SCAN: list keys a page at a time.", reads, func(ctx context.Context, in scanIn) (scanOut, error) {
		return scan(ctx, rdb, in)
	})
}

func set(ctx context.Context, rdb redis.Cmdable, in setIn) (boolOut, error) {
	if err := writable(in.Value); err != nil {
		return boolOut{}, err
	}
	if in.NX && in.XX {
		return boolOut{}, errors.New("nx and xx exclude each other")
	}
	if in.EX < 0 || (in.EX > 0 && in.KeepTTL) {
		return boolOut{}, errors.New("ex must be above zero and excludes keepttl")
	}
	args := redis.SetArgs{TTL: time.Duration(in.EX) * time.Second, KeepTTL: in.KeepTTL}
	switch {
	case in.NX:
		args.Mode = "NX"
	case in.XX:
		args.Mode = "XX"
	}
	err := rdb.SetArgs(ctx, in.Key, in.Value, args).Err()
	if errors.Is(err, redis.Nil) {
		return boolOut{}, nil
	}
	return boolOut{Value: err == nil}, err
}

func scan(ctx context.Context, rdb redis.Cmdable, in scanIn) (scanOut, error) {
	cursor := uint64(0)
	if in.Cursor != "" {
		var err error
		if cursor, err = strconv.ParseUint(in.Cursor, 10, 64); err != nil {
			return scanOut{}, errors.New("cursor must be one a previous scan returned")
		}
	}
	count := in.Count
	if count <= 0 {
		count = defaultScanCount
	}
	keys, next, err := rdb.Scan(ctx, cursor, in.Match, min(count, maxItems)).Result()
	if err != nil {
		return scanOut{}, err
	}
	if err := readable(keys...); err != nil {
		return scanOut{}, err
	}
	if keys == nil {
		keys = []string{}
	}
	return scanOut{Cursor: strconv.FormatUint(next, 10), Keys: keys}, nil
}

func addHashes(s *mcp.Server, rdb redis.Cmdable) {
	add(s, "hget", "HGET: read one field of a hash.", reads, func(ctx context.Context, in fieldIn) (valueOut, error) {
		return oneValue(rdb.HGet(ctx, in.Key, in.Field).Result())
	})
	add(s, "hset", "HSET: write fields of a hash, returning how many are new.", overwrites, func(ctx context.Context, in hsetIn) (intOut, error) {
		if err := some(len(in.Fields), "fields"); err != nil {
			return intOut{}, err
		}
		pairs := make([]any, 0, 2*len(in.Fields))
		for field, value := range in.Fields {
			if err := writable(field, value); err != nil {
				return intOut{}, err
			}
			pairs = append(pairs, field, value)
		}
		return toInt(rdb.HSet(ctx, in.Key, pairs...).Result())
	})
	add(s, "hdel", "HDEL: delete fields of a hash.", overwrites, func(ctx context.Context, in fieldsIn) (intOut, error) {
		if err := some(len(in.Fields), "fields"); err != nil {
			return intOut{}, err
		}
		return toInt(rdb.HDel(ctx, in.Key, in.Fields...).Result())
	})
	add(s, "hgetall", "HGETALL: read a whole hash of at most 1000 fields.", reads, func(ctx context.Context, in keyIn) (hashOut, error) {
		if err := fits(rdb.HLen(ctx, in.Key).Result()); err != nil {
			return hashOut{}, err
		}
		fields, err := rdb.HGetAll(ctx, in.Key).Result()
		if err != nil {
			return hashOut{}, err
		}
		for field, value := range fields {
			if err := readable(field, value); err != nil {
				return hashOut{}, err
			}
		}
		return hashOut{Fields: fields}, nil
	})
}

// fits refuses a collection too large to return whole.
func fits(n int64, err error) error {
	if err != nil {
		return err
	}
	if n > maxItems {
		return fmt.Errorf("the key holds %d elements, over the limit of %d per call", n, maxItems)
	}
	return nil
}

func addLists(s *mcp.Server, rdb redis.Cmdable) {
	push := func(name, description string, do func(context.Context, string, ...any) *redis.IntCmd) {
		add(s, name, description, adds, func(ctx context.Context, in pushIn) (intOut, error) {
			if err := some(len(in.Values), "values"); err != nil {
				return intOut{}, err
			}
			if err := writable(in.Values...); err != nil {
				return intOut{}, err
			}
			values := make([]any, len(in.Values))
			for i, v := range in.Values {
				values[i] = v
			}
			return toInt(do(ctx, in.Key, values...).Result())
		})
	}
	push("lpush", "LPUSH: push onto the head of a list, returning its length.", rdb.LPush)
	push("rpush", "RPUSH: push onto the tail of a list, returning its length.", rdb.RPush)

	pop := func(name, description string, do func(context.Context, string, int) *redis.StringSliceCmd) {
		add(s, name, description, overwrites, func(ctx context.Context, in popIn) (valuesOut, error) {
			count := max(in.Count, 1)
			if err := some(count, "count"); err != nil {
				return valuesOut{}, err
			}
			return manyValues(do(ctx, in.Key, count).Result())
		})
	}
	pop("lpop", "LPOP: remove and return values from the head of a list.", rdb.LPopCount)
	pop("rpop", "RPOP: remove and return values from the tail of a list.", rdb.RPopCount)

	add(s, "lrange", "LRANGE: read at most 1000 values of a list.", reads, func(ctx context.Context, in rangeIn) (valuesOut, error) {
		n, err := rdb.LLen(ctx, in.Key).Result()
		if err != nil {
			return valuesOut{}, err
		}
		if err := fits(span(n, in.Start, in.Stop), nil); err != nil {
			return valuesOut{}, err
		}
		return manyValues(rdb.LRange(ctx, in.Key, in.Start, in.Stop).Result())
	})
	add(s, "llen", "LLEN: the length of a list.", reads, func(ctx context.Context, in keyIn) (intOut, error) {
		return toInt(rdb.LLen(ctx, in.Key).Result())
	})
}

// span is how many elements LRANGE start stop returns from a list of n.
func span(n, start, stop int64) int64 {
	if start < 0 {
		start = max(n+start, 0)
	}
	if stop < 0 {
		stop = n + stop
	}
	stop = min(stop, n-1)
	return max(stop-start+1, 0)
}

func addSets(s *mcp.Server, rdb redis.Cmdable) {
	change := func(name, description string, e effect, do func(context.Context, string, ...any) *redis.IntCmd) {
		add(s, name, description, e, func(ctx context.Context, in membersIn) (intOut, error) {
			if err := some(len(in.Members), "members"); err != nil {
				return intOut{}, err
			}
			if err := writable(in.Members...); err != nil {
				return intOut{}, err
			}
			members := make([]any, len(in.Members))
			for i, m := range in.Members {
				members[i] = m
			}
			return toInt(do(ctx, in.Key, members...).Result())
		})
	}
	change("sadd", "SADD: add members to a set.", adds, rdb.SAdd)
	change("srem", "SREM: remove members from a set.", overwrites, rdb.SRem)

	add(s, "smembers", "SMEMBERS: read a whole set of at most 1000 members.", reads, func(ctx context.Context, in keyIn) (valuesOut, error) {
		if err := fits(rdb.SCard(ctx, in.Key).Result()); err != nil {
			return valuesOut{}, err
		}
		return manyValues(rdb.SMembers(ctx, in.Key).Result())
	})
	add(s, "sismember", "SISMEMBER: whether a value is in a set.", reads, func(ctx context.Context, in memberIn) (boolOut, error) {
		return toBool(rdb.SIsMember(ctx, in.Key, in.Member).Result())
	})
}
