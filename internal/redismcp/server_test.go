package redismcp

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"
)

// Like the durable-bucket tests, these need a live Redis and are skipped rather
// than faked without one. CI provides it.
func live(t *testing.T) (*mcp.ClientSession, *redis.Client, string) {
	t.Helper()
	url := os.Getenv("MCP_BEAVER_TEST_REDIS_URL")
	if url == "" {
		t.Skip("set MCP_BEAVER_TEST_REDIS_URL to a live Redis")
	}
	opts, err := redis.ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(opts)
	prefix := "redis-mcp-test:" + t.Name() + ":"
	t.Cleanup(func() {
		ctx := context.Background()
		iter := rdb.Scan(ctx, 0, prefix+"*", 100).Iterator()
		for iter.Next(ctx) {
			rdb.Del(ctx, iter.Val())
		}
		_ = rdb.Close()
	})
	return connect(t, rdb), rdb, prefix
}

func connect(t *testing.T, rdb redis.Cmdable) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverSide, clientSide := mcp.NewInMemoryTransports()
	if _, err := NewServer(rdb).Connect(ctx, serverSide, nil); err != nil {
		t.Fatal(err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "t", Version: "0"}, nil).Connect(ctx, clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

// call returns the structured result as JSON, or the error text.
func call(t *testing.T, s *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := s.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error(), true
	}
	if res.IsError {
		return res.Content[0].(*mcp.TextContent).Text, true
	}
	out, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), false
}

// The surface is the contract: a verb added here is a new way to reach the store.
func TestSurfaceIsTheDataVerbsAndTakesNoTarget(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	listed, err := connect(t, rdb).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range listed.Tools {
		names = append(names, tool.Name)
		schema, _ := json.Marshal(tool.InputSchema)
		for _, target := range []string{`"host"`, `"addr"`, `"db"`, `"url"`, `"password"`} {
			if strings.Contains(string(schema), target) {
				t.Errorf("%s takes %s", tool.Name, target)
			}
		}
	}
	slices.Sort(names)
	want := strings.Fields("decr decrby del exists expire get hdel hget hgetall hset incr incrby llen lpop lpush lrange persist rpop rpush sadd scan set sismember smembers srem ttl")
	if !slices.Equal(names, want) {
		t.Fatalf("tools = %v", names)
	}
}

func TestVerbsAgainstRedis(t *testing.T) {
	s, _, p := live(t)
	for _, step := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"get", map[string]any{"key": p + "s"}, `{"value":null}`},
		{"set", map[string]any{"key": p + "s", "value": "one"}, `{"value":true}`},
		{"set", map[string]any{"key": p + "s", "value": "two", "nx": true}, `{"value":false}`},
		{"get", map[string]any{"key": p + "s"}, `{"value":"one"}`},
		{"ttl", map[string]any{"key": p + "s"}, `{"value":-1}`},
		{"expire", map[string]any{"key": p + "s", "seconds": 100}, `{"value":true}`},
		{"ttl", map[string]any{"key": p + "s"}, `{"value":100}`},
		{"persist", map[string]any{"key": p + "s"}, `{"value":true}`},
		{"exists", map[string]any{"keys": []string{p + "s", p + "none"}}, `{"value":1}`},
		{"del", map[string]any{"keys": []string{p + "s"}}, `{"value":1}`},
		{"ttl", map[string]any{"key": p + "s"}, `{"value":-2}`},
		{"incr", map[string]any{"key": p + "n"}, `{"value":1}`},
		{"incrby", map[string]any{"key": p + "n", "increment": 9}, `{"value":10}`},
		{"decr", map[string]any{"key": p + "n"}, `{"value":9}`},
		{"decrby", map[string]any{"key": p + "n", "decrement": 4}, `{"value":5}`},
		{"hset", map[string]any{"key": p + "h", "fields": map[string]any{"a": "1", "b": "2"}}, `{"value":2}`},
		{"hget", map[string]any{"key": p + "h", "field": "a"}, `{"value":"1"}`},
		{"hdel", map[string]any{"key": p + "h", "fields": []string{"a"}}, `{"value":1}`},
		{"hgetall", map[string]any{"key": p + "h"}, `{"fields":{"b":"2"}}`},
		{"rpush", map[string]any{"key": p + "l", "values": []string{"b", "c"}}, `{"value":2}`},
		{"lpush", map[string]any{"key": p + "l", "values": []string{"a"}}, `{"value":3}`},
		{"llen", map[string]any{"key": p + "l"}, `{"value":3}`},
		{"lrange", map[string]any{"key": p + "l", "start": 0, "stop": -1}, `{"values":["a","b","c"]}`},
		{"lpop", map[string]any{"key": p + "l"}, `{"values":["a"]}`},
		{"rpop", map[string]any{"key": p + "l", "count": 5}, `{"values":["c","b"]}`},
		{"lpop", map[string]any{"key": p + "l"}, `{"values":[]}`},
		{"sadd", map[string]any{"key": p + "set", "members": []string{"x", "y"}}, `{"value":2}`},
		{"sismember", map[string]any{"key": p + "set", "member": "x"}, `{"value":true}`},
		{"srem", map[string]any{"key": p + "set", "members": []string{"x"}}, `{"value":1}`},
		{"smembers", map[string]any{"key": p + "set"}, `{"values":["y"]}`},
	} {
		got, isErr := call(t, s, step.tool, step.args)
		if isErr || got != step.want {
			t.Fatalf("%s %v = %s (error %v), want %s", step.tool, step.args, got, isErr, step.want)
		}
	}
	found, cursor := 0, ""
	for range 1000 {
		got, isErr := call(t, s, "scan", map[string]any{"cursor": cursor, "match": p + "*", "count": 2})
		var page scanOut
		if isErr || json.Unmarshal([]byte(got), &page) != nil {
			t.Fatalf("scan: %s", got)
		}
		found += len(page.Keys)
		if cursor = page.Cursor; cursor == "0" {
			break
		}
	}
	if found < 3 {
		t.Fatalf("scan found %d keys, want the hash, counter, and set", found)
	}
}

func TestBoundsRefuseBeforeReturning(t *testing.T) {
	s, rdb, p := live(t)
	ctx := context.Background()
	members := make([]any, maxItems+1)
	for i := range members {
		members[i] = i
	}
	rdb.RPush(ctx, p+"long", members...)
	rdb.SAdd(ctx, p+"wide", members...)
	rdb.Set(ctx, p+"binary", "\xff\xfe", 0)
	rdb.Set(ctx, p+"big", strings.Repeat("a", maxValueBytes+1), 0)
	for name, step := range map[string]struct {
		tool string
		args map[string]any
	}{
		"long range":    {"lrange", map[string]any{"key": p + "long", "start": 0, "stop": -1}},
		"wide set":      {"smembers", map[string]any{"key": p + "wide"}},
		"binary value":  {"get", map[string]any{"key": p + "binary"}},
		"big read":      {"get", map[string]any{"key": p + "big"}},
		"big write":     {"set", map[string]any{"key": p + "w", "value": strings.Repeat("a", maxValueBytes+1)}},
		"expire to now": {"expire", map[string]any{"key": p + "long", "seconds": 0}},
		"no keys":       {"del", map[string]any{"keys": []string{}}},
		"extra target":  {"get", map[string]any{"key": p + "x", "host": "redis"}},
	} {
		if got, isErr := call(t, s, step.tool, step.args); !isErr {
			t.Errorf("%s: served %.80s", name, got)
		}
	}
	got, isErr := call(t, s, "lrange", map[string]any{"key": p + "long", "start": -2, "stop": -1})
	if isErr || got != `{"values":["999","1000"]}` {
		t.Errorf("a short range of a long list = %s", got)
	}
}
