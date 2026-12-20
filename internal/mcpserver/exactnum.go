package mcpserver

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
)

// A float64 holds every whole number of up to this many digits.
const exactDigitRun = 15

// decodeExact decodes raw as encoding/json would, except that a whole number a
// float64 would change stays a json.Number. It reports false when raw holds no
// number long enough to matter, or does not decode.
func decodeExact(raw []byte) (any, bool) {
	if !longDigitRun(raw) {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if dec.Decode(&value) != nil {
		return nil, false
	}
	return narrowNumbers(value), true
}

// unmarshalArguments decodes a tool's argument object for a caller that will
// encode it again, keeping the digits of a long whole number.
func unmarshalArguments(raw []byte, args *map[string]any) error {
	if err := json.Unmarshal(raw, args); err != nil {
		return err
	}
	if exact, ok := decodeExact(raw); ok {
		*args, _ = exact.(map[string]any)
	}
	return nil
}

func longDigitRun(raw []byte) bool {
	run := 0
	for _, c := range raw {
		if c < '0' || c > '9' {
			run = 0
			continue
		}
		if run++; run > exactDigitRun {
			return true
		}
	}
	return false
}

// narrowNumbers turns back into float64 every number that survives the trip, so
// code that type-switches on float64 sees what it always has.
func narrowNumbers(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			typed[key] = narrowNumbers(child)
		}
	case []any:
		for i, child := range typed {
			typed[i] = narrowNumbers(child)
		}
	case json.Number:
		f, err := strconv.ParseFloat(string(typed), 64)
		if err != nil || (!strings.ContainsAny(string(typed), ".eE") && strconv.FormatFloat(f, 'f', -1, 64) != string(typed)) {
			return typed
		}
		return f
	}
	return value
}

// exactResult restores the digits umbra's float64 decode dropped. A Decoded that
// is not the plain decoding of Raw is some other projection and stays as it is.
func exactResult(decoded any, raw []byte) any {
	exact, ok := decodeExact(raw)
	if !ok {
		return decoded
	}
	var plain any
	if json.Unmarshal(raw, &plain) != nil || !reflect.DeepEqual(plain, decoded) {
		return decoded
	}
	return exact
}
