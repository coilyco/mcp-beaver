// Package redismcp is a first-party MCP server over one Redis, run beside
// mcp-beaver in upstream mode (COI-1050). The surface is the CLI's data verbs.
// A command absent here has no path to Redis: nothing forwards a raw command.
package redismcp

import (
	"context"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/redis/go-redis/v9"
)

const (
	// maxValueBytes bounds one string, in either direction.
	maxValueBytes = 1 << 20
	// maxItems bounds the elements one call writes or returns.
	maxItems = 1000
	// defaultScanCount is the COUNT hint a scan passes when the caller does not.
	defaultScanCount = 100
)

// Version is stamped into the served implementation.
var Version = "dev"

type keyIn struct {
	Key string `json:"key" jsonschema:"the key"`
}

type keysIn struct {
	Keys []string `json:"keys" jsonschema:"the keys, at most 1000"`
}

type valueOut struct {
	Value *string `json:"value" jsonschema:"the value, null when it does not exist"`
}

type valuesOut struct {
	Values []string `json:"values"`
}

type intOut struct {
	Value int64 `json:"value"`
}

type boolOut struct {
	Value bool `json:"value"`
}

type setIn struct {
	Key     string `json:"key" jsonschema:"the key"`
	Value   string `json:"value" jsonschema:"the value, at most 1 MiB"`
	EX      int64  `json:"ex,omitempty" jsonschema:"expire after this many seconds"`
	NX      bool   `json:"nx,omitempty" jsonschema:"set only if the key does not exist"`
	XX      bool   `json:"xx,omitempty" jsonschema:"set only if the key exists"`
	KeepTTL bool   `json:"keepttl,omitempty" jsonschema:"keep the key's current expiry"`
}

type expireIn struct {
	Key     string `json:"key" jsonschema:"the key"`
	Seconds int64  `json:"seconds" jsonschema:"seconds to live, above zero"`
}

type incrByIn struct {
	Key       string `json:"key" jsonschema:"the key"`
	Increment int64  `json:"increment" jsonschema:"amount to add"`
}

type decrByIn struct {
	Key       string `json:"key" jsonschema:"the key"`
	Decrement int64  `json:"decrement" jsonschema:"amount to subtract"`
}

type fieldIn struct {
	Key   string `json:"key" jsonschema:"the hash key"`
	Field string `json:"field" jsonschema:"the field"`
}

type hsetIn struct {
	Key    string            `json:"key" jsonschema:"the hash key"`
	Fields map[string]string `json:"fields" jsonschema:"field to value, at most 1000 fields"`
}

type fieldsIn struct {
	Key    string   `json:"key" jsonschema:"the hash key"`
	Fields []string `json:"fields" jsonschema:"the fields, at most 1000"`
}

type hashOut struct {
	Fields map[string]string `json:"fields"`
}

type pushIn struct {
	Key    string   `json:"key" jsonschema:"the list key"`
	Values []string `json:"values" jsonschema:"values to push, at most 1000"`
}

type popIn struct {
	Key   string `json:"key" jsonschema:"the list key"`
	Count int    `json:"count,omitempty" jsonschema:"how many to pop, default 1, at most 1000"`
}

type rangeIn struct {
	Key   string `json:"key" jsonschema:"the list key"`
	Start int64  `json:"start" jsonschema:"first index, negative counts from the end"`
	Stop  int64  `json:"stop" jsonschema:"last index, inclusive, negative counts from the end"`
}

type membersIn struct {
	Key     string   `json:"key" jsonschema:"the set key"`
	Members []string `json:"members" jsonschema:"the members, at most 1000"`
}

type memberIn struct {
	Key    string `json:"key" jsonschema:"the set key"`
	Member string `json:"member" jsonschema:"the member"`
}

type scanIn struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"cursor from the previous page, empty to start"`
	Match  string `json:"match,omitempty" jsonschema:"glob pattern the key must match"`
	Count  int64  `json:"count,omitempty" jsonschema:"work hint per page, at most 1000"`
}

type scanOut struct {
	Cursor string   `json:"cursor" jsonschema:"pass back to continue, 0 when the scan is complete"`
	Keys   []string `json:"keys"`
}

// effect is what a verb does to stored data, stated as its annotations.
type effect int

const (
	reads effect = iota
	adds
	overwrites
)

func add[In, Out any](s *mcp.Server, name, description string, e effect, run func(context.Context, In) (Out, error)) {
	destructive, closed := e == overwrites, false
	mcp.AddTool(s, &mcp.Tool{
		Name:        name,
		Description: description,
		Annotations: &mcp.ToolAnnotations{
			ReadOnlyHint:    e == reads,
			DestructiveHint: &destructive,
			OpenWorldHint:   &closed,
		},
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in In) (*mcp.CallToolResult, Out, error) {
		out, err := run(ctx, in)
		return nil, out, err
	})
}

// NewServer serves the data verbs against the one Redis rdb already names. No
// tool takes an address or a database, so a caller cannot choose the target.
func NewServer(rdb redis.Cmdable) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "redis-mcp", Version: Version}, nil)
	addStrings(s, rdb)
	addHashes(s, rdb)
	addLists(s, rdb)
	addSets(s, rdb)
	return s
}

func some(n int, what string) error {
	if n == 0 {
		return fmt.Errorf("%s: at least one is required", what)
	}
	if n > maxItems {
		return fmt.Errorf("%s: %d is over the limit of %d per call", what, n, maxItems)
	}
	return nil
}

func writable(values ...string) error {
	for _, v := range values {
		if len(v) > maxValueBytes {
			return fmt.Errorf("a value is %d bytes, over the limit of %d", len(v), maxValueBytes)
		}
	}
	return nil
}

// readable refuses bytes JSON would silently rewrite.
func readable(values ...string) error {
	for _, v := range values {
		if !utf8.ValidString(v) {
			return errors.New("a stored value is not UTF-8 text, and this server returns text only")
		}
		if len(v) > maxValueBytes {
			return fmt.Errorf("a stored value is over the limit of %d bytes", maxValueBytes)
		}
	}
	return nil
}

func oneValue(v string, err error) (valueOut, error) {
	if errors.Is(err, redis.Nil) {
		return valueOut{}, nil
	}
	if err != nil {
		return valueOut{}, err
	}
	if err := readable(v); err != nil {
		return valueOut{}, err
	}
	return valueOut{Value: &v}, nil
}

func manyValues(v []string, err error) (valuesOut, error) {
	if errors.Is(err, redis.Nil) {
		return valuesOut{Values: []string{}}, nil
	}
	if err != nil {
		return valuesOut{}, err
	}
	if err := readable(v...); err != nil {
		return valuesOut{}, err
	}
	if v == nil {
		v = []string{}
	}
	return valuesOut{Values: v}, nil
}
