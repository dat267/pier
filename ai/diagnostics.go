package ai

import (
	"encoding/json"
	"fmt"
	"time"
)

// Port of utils/diagnostics.ts.

// DiagnosticErrorInfo describes a thrown provider/runtime error, redacted.
type DiagnosticErrorInfo struct {
	Name    *string         `json:"name,omitempty"`
	Message string          `json:"message"`
	Stack   *string         `json:"stack,omitempty"`
	Code    json.RawMessage `json:"code,omitempty"` // string | number
}

// AssistantMessageDiagnostic is a redacted provider/runtime diagnostic for
// failures and recoveries.
type AssistantMessageDiagnostic struct {
	Type      string               `json:"type"`
	Timestamp int64                `json:"timestamp"`
	Error     *DiagnosticErrorInfo `json:"error,omitempty"`
	Details   json.RawMessage      `json:"details,omitempty"` // JsonObject
}

// FormatThrownValue renders a thrown value the way upstream does: an error's
// message (or its name when the message is empty), or String(value).
func FormatThrownValue(err error) string {
	if err == nil {
		return "undefined"
	}
	msg := err.Error()
	if msg == "" {
		if n, ok := err.(Namer); ok {
			if name := n.ErrorName(); name != "" {
				return name
			}
		}
		return fmt.Sprintf("%T", err)
	}
	return msg
}

// Namer lets an error supply the Name a JS Error would carry.
type Namer interface{ ErrorName() string }

// StackFormatter lets an error supply the Stack a JS Error would carry.
type StackFormatter interface{ ErrorStack() string }

// ExtractDiagnosticError builds a DiagnosticErrorInfo from a Go error.
// Go errors have no name/stack split like JS Errors; D320 uses Namer when
// provided and otherwise records the Go dynamic type as Name.
func ExtractDiagnosticError(err error) DiagnosticErrorInfo {
	if err == nil {
		name := "ThrownValue"
		return DiagnosticErrorInfo{Name: &name, Message: "undefined"}
	}
	info := DiagnosticErrorInfo{Message: FormatThrownValue(err)}
	if n, ok := err.(Namer); ok {
		if name := n.ErrorName(); name != "" {
			info.Name = &name
		}
	} else {
		name := fmt.Sprintf("%T", err)
		info.Name = &name
	}
	if sf, ok := err.(StackFormatter); ok {
		if stack := sf.ErrorStack(); stack != "" {
			info.Stack = &stack
		}
	}
	if coder, ok := err.(interface{ ErrorCode() any }); ok {
		switch code := coder.ErrorCode().(type) {
		case string:
			info.Code, _ = MarshalJSON(code)
		case int:
			info.Code, _ = MarshalJSON(code)
		case int64:
			info.Code, _ = MarshalJSON(code)
		case float64:
			info.Code, _ = MarshalJSON(code)
		}
	}
	return info
}

// CreateAssistantMessageDiagnostic builds a diagnostic stamped with the
// current time.
func CreateAssistantMessageDiagnostic(typ string, err error, details json.RawMessage) AssistantMessageDiagnostic {
	return AssistantMessageDiagnostic{
		Type:      typ,
		Timestamp: time.Now().UnixMilli(),
		Error:     new(ExtractDiagnosticError(err)),
		Details:   details,
	}
}

// AppendAssistantMessageDiagnostic appends to a message's diagnostics.
func AppendAssistantMessageDiagnostic(message *AssistantMessage, diagnostic AssistantMessageDiagnostic) {
	message.Diagnostics = append(message.Diagnostics, diagnostic)
}
