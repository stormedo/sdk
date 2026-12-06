package stormedo

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"strconv"
	"unicode/utf8"
)

// parseTokenJSON decodes a token header or claims object. It rejects invalid
// UTF-8, anything other than one JSON object, and duplicated top level keys,
// which encoding/json would otherwise resolve silently to the last value.
func parseTokenJSON(data []byte) (map[string]json.RawMessage, error) {
	if !utf8.Valid(data) {
		return nil, verificationError(CodeMalformedToken)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, verificationError(CodeMalformedToken)
	}
	fields := map[string]json.RawMessage{}
	for decoder.More() {
		token, err := decoder.Token()
		key, ok := token.(string)
		if err != nil || !ok {
			return nil, verificationError(CodeMalformedToken)
		}
		if _, duplicate := fields[key]; duplicate {
			return nil, verificationError(CodeMalformedToken)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, verificationError(CodeMalformedToken)
		}
		fields[key] = value
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, verificationError(CodeMalformedToken)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, verificationError(CodeMalformedToken)
	}
	return fields, nil
}

func jsonString(raw json.RawMessage) (string, bool) {
	var value string
	if len(raw) == 0 || raw[0] != '"' || json.Unmarshal(raw, &value) != nil {
		return "", false
	}
	return value, true
}

// jsonSafeInteger accepts a JSON number with an integral value no larger in
// magnitude than 2^53 - 1, the same numbers JavaScript accepts as safe
// integers, so 1.0 and 1e3 are accepted like in the other SDKs.
func jsonSafeInteger(raw json.RawMessage) (int64, bool) {
	if len(raw) == 0 || (raw[0] != '-' && (raw[0] < '0' || raw[0] > '9')) {
		return 0, false
	}
	value, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || value != math.Trunc(value) || math.Abs(value) > 1<<53-1 {
		return 0, false
	}
	return int64(value), true
}
