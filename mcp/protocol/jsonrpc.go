package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"math"
	"regexp"
	"strconv"

	"github.com/dat267/pier/ai"
)

// JsonRpcId is upstream's `string | number` request id. The zero value is
// the number 0; String reports whether the id was a string.
type JsonRpcId struct {
	Str   string
	Num   float64
	IsStr bool
}

// StringId builds a string id.
func StringId(s string) JsonRpcId { return JsonRpcId{Str: s, IsStr: true} }

// NumberId builds a numeric id.
func NumberId(n float64) JsonRpcId { return JsonRpcId{Num: n} }

// String renders the id as JSON text (a quoted string or a bare number).
func (id JsonRpcId) String() string {
	if id.IsStr {
		enc, _ := ai.MarshalJSON(id.Str)
		return string(enc)
	}
	return formatJSONNumber(id.Num)
}

// MarshalJSON encodes the id as a JSON string or number.
func (id JsonRpcId) MarshalJSON() ([]byte, error) {
	if id.IsStr {
		return ai.MarshalJSON(id.Str)
	}
	return []byte(formatJSONNumber(id.Num)), nil
}

// UnmarshalJSON decodes either arm; other JSON types are rejected (upstream
// isJsonRpcId).
func (id *JsonRpcId) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		id.IsStr, id.Num = true, 0
		return json.Unmarshal(data, &id.Str)
	}
	var num *float64
	if err := json.Unmarshal(data, &num); err != nil || num == nil {
		return errors.New("json-rpc id must be a string or a finite number")
	}
	id.IsStr, id.Str, id.Num = false, "", *num
	return nil
}

// formatJSONNumber renders a number the way JSON.stringify does. Go's encoder
// matches it for every finite value except the negative zero, which Go prints
// "-0" and JavaScript prints "0" (JSON.stringify(-0)). The id is also the value
// the streamable HTTP transport compares to decide a response answered its
// request, so keeping the sign made -0 and 0 look like different requests.
// A non-finite value has no JSON text at all; it never reaches here because
// IsJsonRpcId rejects it on the way in.
func formatJSONNumber(n float64) string {
	if n == 0 {
		return "0"
	}
	enc, err := json.Marshal(n)
	if err != nil {
		return "null"
	}
	return string(enc)
}

var ownRequestIDPattern = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// NormalizeOwnRequestID maps a canonical integer string to the number. The
// client's request ids and progress tokens are integers, and some servers echo
// them back as strings ("1" for 1) (jsonrpc.ts normalizeOwnRequestId, pi v1.7.0).
func NormalizeOwnRequestID(id JsonRpcId) JsonRpcId {
	if id.IsStr && ownRequestIDPattern.MatchString(id.Str) {
		if n, err := strconv.ParseFloat(id.Str, 64); err == nil {
			return NumberId(n)
		}
	}
	return id
}

// JsonRpcRequest is a request expecting a response (upstream
// JsonRpcRequest).
type JsonRpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      JsonRpcId       `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JsonRpcNotification is a one-way message (upstream JsonRpcNotification).
type JsonRpcNotification struct {
	JSONRPC string          `json:"jsonrpc"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// JsonRpcErrorObject is the `error` member of a failure response (upstream
// JsonRpcErrorObject).
type JsonRpcErrorObject struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// JsonRpcResponse is upstream's success-or-error union, kept as a struct so
// decoders can branch on the members without a second parse.
type JsonRpcResponse struct {
	JSONRPC string              `json:"jsonrpc"`
	ID      JsonRpcId           `json:"id"`
	Result  json.RawMessage     `json:"result,omitempty"`
	Error   *JsonRpcErrorObject `json:"error,omitempty"`
}

// IsJsonRpcId mirrors upstream's isJsonRpcId on a decoded value. Numbers
// arrive as json.Number when decoded with UseNumber.
func IsJsonRpcId(value any) bool {
	switch v := value.(type) {
	case string:
		return true
	case float64:
		return !math.IsNaN(v) && !math.IsInf(v, 0)
	case json.Number:
		n, err := v.Float64()
		return err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	return false
}

// IsJsonRpcRequest mirrors upstream's isJsonRpcRequest on a decoded value.
func IsJsonRpcRequest(message any) bool {
	m, ok := message.(map[string]any)
	if !ok {
		return false
	}
	if m["jsonrpc"] != JSONRPCVersion || !IsJsonRpcId(m["id"]) {
		return false
	}
	_, ok = m["method"].(string)
	return ok
}

// IsJsonRpcNotification mirrors upstream's isJsonRpcNotification.
func IsJsonRpcNotification(message any) bool {
	m, ok := message.(map[string]any)
	if !ok {
		return false
	}
	if m["jsonrpc"] != JSONRPCVersion {
		return false
	}
	if _, has := m["id"]; has {
		return false
	}
	_, ok = m["method"].(string)
	return ok
}

// IsJsonRpcResponse mirrors upstream's isJsonRpcResponse.
func IsJsonRpcResponse(message any) bool {
	m, ok := message.(map[string]any)
	if !ok || m["jsonrpc"] != JSONRPCVersion || !IsJsonRpcId(m["id"]) {
		return false
	}
	if _, has := m["result"]; has {
		_, hasErr := m["error"]
		return !hasErr
	}
	errObj, hasErr := m["error"].(map[string]any)
	if !hasErr || errObj == nil {
		return false
	}
	switch errObj["code"].(type) {
	case float64, json.Number:
	default:
		return false
	}
	_, ok = errObj["message"].(string)
	return ok
}

// ParseJsonRpcMessage validates a decoded value as exactly one JSON-RPC
// message (upstream parseJsonRpcMessage); anything else is an
// InvalidRequest McpError.
func ParseJsonRpcMessage(value any) error {
	if IsJsonRpcRequest(value) || IsJsonRpcNotification(value) || IsJsonRpcResponse(value) {
		return nil
	}
	return &McpError{Code: JSONRPCErrorCode.InvalidRequest, Msg: "Invalid JSON-RPC message"}
}

// ParseMessageBytes decodes raw JSON bytes and validates them as one
// JSON-RPC message.
func ParseMessageBytes(data []byte) error {
	value, err := decodeJSONValue(data)
	if err != nil {
		return &McpError{Code: JSONRPCErrorCode.ParseError, Msg: "Invalid JSON"}
	}
	return ParseJsonRpcMessage(value)
}

// DecodeMessage decodes raw JSON bytes into the concrete message shape:
// *JsonRpcRequest, *JsonRpcNotification, or *JsonRpcResponse.
func DecodeMessage(data []byte) (any, error) {
	value, err := decodeJSONValue(data)
	if err != nil {
		return nil, &McpError{Code: JSONRPCErrorCode.ParseError, Msg: "Invalid JSON"}
	}
	if err := ParseJsonRpcMessage(value); err != nil {
		return nil, err
	}
	if IsJsonRpcRequest(value) {
		var request JsonRpcRequest
		if err := json.Unmarshal(data, &request); err != nil {
			return nil, err
		}
		return &request, nil
	}
	if IsJsonRpcNotification(value) {
		var notification JsonRpcNotification
		if err := json.Unmarshal(data, &notification); err != nil {
			return nil, err
		}
		return &notification, nil
	}
	var response JsonRpcResponse
	if err := json.Unmarshal(data, &response); err != nil {
		// The reference's error code is a JSON number, which is a double, so a
		// fractional code is a valid response there (jsonrpc.ts:107). The port
		// models the code as an int, so truncate it the way JS would coerce it
		// rather than leaking a raw unmarshal error out of DecodeMessage.
		if rewritten, ok := truncateErrorCode(data); ok {
			response = JsonRpcResponse{}
			if retryErr := json.Unmarshal(rewritten, &response); retryErr != nil {
				return nil, retryErr
			}
			return &response, nil
		}
		return nil, err
	}
	return &response, nil
}

// truncateErrorCode rewrites a fractional `error.code` to its integer part so the
// typed decode accepts it. Numbers that already fit are left to the caller.
//
// D508: the reference keeps the code as a double (jsonrpc.ts:107), so it accepts
// a code the port's int cannot hold at all (1e300). Those still fail here with the
// unmarshal error; widening McpError.Code would touch every construction site and
// comparison for a value no server sends.
func truncateErrorCode(data []byte) ([]byte, bool) {
	var raw struct {
		Error *struct {
			Code json.RawMessage `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &raw); err != nil || raw.Error == nil || len(raw.Error.Code) == 0 {
		return nil, false
	}
	codeText := string(raw.Error.Code)
	number, err := strconv.ParseFloat(codeText, 64)
	if err != nil || math.IsNaN(number) || math.IsInf(number, 0) {
		return nil, false
	}
	// A plain integer literal already decodes into the int field; if the first
	// decode failed for such a literal, another field is at fault. Every other
	// numeric spelling (1.0, 1e2, -0.0, 1.5) needs its integral part written as
	// a plain decimal so encoding/json can decode it.
	if _, intErr := strconv.ParseInt(codeText, 10, 64); intErr == nil {
		return nil, false
	}
	truncated := math.Trunc(number)
	if truncated < -9223372036854775808.0 || truncated >= 9223372036854775808.0 {
		return nil, false // D508: values outside int64 still fail.
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(data, &object); err != nil {
		return nil, false
	}
	var errorObject map[string]json.RawMessage
	if err := json.Unmarshal(object["error"], &errorObject); err != nil {
		return nil, false
	}
	errorObject["code"] = json.RawMessage(strconv.FormatInt(int64(truncated), 10))
	encoded, err := json.Marshal(errorObject)
	if err != nil {
		return nil, false
	}
	object["error"] = encoded
	rewritten, err := json.Marshal(object)
	if err != nil {
		return nil, false
	}
	return rewritten, true
}

// decodeJSONValue decodes one JSON value with numbers preserved, rejecting
// trailing data like JSON.parse (Decoder.Decode alone accepts it).
func decodeJSONValue(data []byte) (any, error) {
	var value any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected data after the JSON value")
	}
	return value, nil
}
