package ai

import (
	"strings"
	"testing"
)

type diagnosticCodeError struct{ code any }

func (e diagnosticCodeError) Error() string  { return "boom" }
func (e diagnosticCodeError) ErrorCode() any { return e.code }

type diagnosticNamedError struct{}

func (diagnosticNamedError) Error() string     { return "" }
func (diagnosticNamedError) ErrorName() string { return "CustomError" }

// Reference: utils/diagnostics.ts formatThrownValue uses `error.message ||
// error.name`, so an error with an empty message reports its name in both the
// message and the diagnostic's Name.
func TestDiagnosticErrorWithEmptyMessageUsesNamerForMessage(t *testing.T) {
	if got := FormatThrownValue(diagnosticNamedError{}); got != "CustomError" {
		t.Fatalf("FormatThrownValue = %q, want CustomError", got)
	}
	info := ExtractDiagnosticError(diagnosticNamedError{})
	if info.Message != "CustomError" || info.Name == nil || *info.Name != "CustomError" {
		t.Fatalf("info = %+v, want message and name CustomError", info)
	}
}

// Reference: pi v1.4.0 utils/diagnostics.ts reads Error.name; Go uses the
// dynamic type name when an error does not provide Namer.
func TestDiagnosticErrorUsesGoTypeNameWithoutNamer(t *testing.T) {
	info := ExtractDiagnosticError(diagnosticCodeError{code: "x"})
	if info.Name == nil || *info.Name != "ai.diagnosticCodeError" {
		t.Fatalf("name = %v, want Go dynamic type name", info.Name)
	}
}

// Diagnostics are persisted with JSON.stringify, which does not HTML-escape.
func TestDiagnosticCodeDoesNotHTMLEscape(t *testing.T) {
	info := ExtractDiagnosticError(diagnosticCodeError{code: "a < b & c > d"})
	if info.Code == nil {
		t.Fatal("code missing")
	}
	for _, escaped := range []string{`\u003c`, `\u0026`, `\u003e`} {
		if strings.Contains(string(info.Code), escaped) {
			t.Fatalf("diagnostic code HTML-escaped: %s", info.Code)
		}
	}
	if string(info.Code) != `"a < b & c > d"` {
		t.Fatalf("code = %s", info.Code)
	}
}
