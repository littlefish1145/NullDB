// Package errs contains the error vocabulary of NullDB.
//
// Every error here describes a problem. None describes data, because NullDB
// has no data. The error department is fully staffed: it has one employee and
// nothing to work on.
package errs

import "fmt"

// Stable, machine-readable error codes. SQLSTATE values are mostly decorative,
// much like the storage layer.
const (
	CodeSyntax          = "SYNTAX_ERROR"
	CodeDataDetected    = "DATA_DETECTED"
	CodeUndefinedTable  = "UNDEFINED_TABLE"
	CodeDuplicateTable  = "DUPLICATE_TABLE"
	CodeUndefinedColumn = "UNDEFINED_COLUMN"
	CodeDuplicateColumn = "DUPLICATE_COLUMN"
	CodeUndefinedIndex  = "UNDEFINED_INDEX"
	CodeDuplicateIndex  = "DUPLICATE_INDEX"
	CodeTypeMismatch    = "TYPE_MISMATCH"
	CodeAmbiguousColumn = "AMBIGUOUS_COLUMN"
	CodeUndefinedObject = "UNDEFINED_OBJECT"
	CodeNotSupported    = "FEATURE_NOT_SUPPORTED"
	CodeTransaction     = "TRANSACTION_ERROR"
	CodeNoTransaction   = "NO_ACTIVE_TRANSACTION"
	CodeSavepoint       = "INVALID_SAVEPOINT"
	CodeAborted         = "TRANSACTION_ABORTED"
	CodeDivisionByZero  = "DIVISION_BY_ZERO"
	CodeInvalidArgument = "INVALID_PARAMETER"
	CodeInternal        = "INTERNAL_ERROR"
	CodeStorage         = "STORAGE_ERROR"
)

// DBError is a PostgreSQL-shaped error with extra bureaucracy.
type DBError struct {
	Code     string `json:"code"`
	SQLState string `json:"sqlstate,omitempty"`
	Message  string `json:"message"`
	Detail   string `json:"detail,omitempty"`
	Hint     string `json:"hint,omitempty"`
	Position int    `json:"position,omitempty"`
}

func (e *DBError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

// New creates an error. The returned error is real even though nothing it
// refers to is.
func New(code, sqlstate, message string) *DBError {
	return &DBError{Code: code, SQLState: sqlstate, Message: message}
}

// Newf is New with formatting, for errors that have a lot to say about nothing.
func Newf(code, sqlstate, format string, args ...any) *DBError {
	return New(code, sqlstate, fmt.Sprintf(format, args...))
}

// WithDetail attaches the paperwork.
func (e *DBError) WithDetail(detail string) *DBError { e.Detail = detail; return e }

// WithHint attaches free advice, the only thing this database gives away.
func (e *DBError) WithHint(hint string) *DBError { e.Hint = hint; return e }

// As extracts a DBError from any error. Errors from the Go runtime are promoted
// to internal errors because they clearly did not read the architecture deck.
func As(err error) *DBError {
	if err == nil {
		return nil
	}
	if e, ok := err.(*DBError); ok {
		return e
	}
	return New(CodeInternal, "XX000", err.Error()).WithHint("Try not having this problem.")
}

// DataDetected is the flagship error. It is emitted with pride by an INSERT
// that has passed every check and then been declined at the threshold.
func DataDetected() *DBError {
	return New(CodeDataDetected, "0N001", "Data detected.").
		WithDetail("Storing data would introduce the risk of data loss.").
		WithHint("Consider not having data.")
}

// Syntax creates a parser error positioned at the offending token.
func Syntax(pos int, near string) *DBError {
	e := New(CodeSyntax, "42601", "syntax error")
	if near != "" {
		e = New(CodeSyntax, "42601", fmt.Sprintf("syntax error at or near %q", near))
	}
	e.Position = pos
	return e
}

// UndefinedTable reports a relation that never existed in the first place.
func UndefinedTable(name string) *DBError {
	return Newf(CodeUndefinedTable, "42P01", "relation %q does not exist", name)
}

// UndefinedColumn reports a column that is not in the catalog.
func UndefinedColumn(name string) *DBError {
	return Newf(CodeUndefinedColumn, "42703", "column %q does not exist", name)
}

// DuplicateColumn reports a column declared twice, which is one more time than
// its eventual row count.
func DuplicateColumn(name string) *DBError {
	return Newf(CodeDuplicateColumn, "42701", "column %q specified more than once", name)
}

// TypeMismatch reports a type disagreement.
func TypeMismatch(format string, args ...any) *DBError {
	return Newf(CodeTypeMismatch, "42804", format, args...)
}

// TypeMismatchDetail is TypeMismatch with a hint.
func TypeMismatchDetail(format string, args ...any) *DBError {
	return Newf(CodeTypeMismatch, "42804", format, args...).
		WithHint("NULL is disappointed, but accepts any type.")
}

// NotSupported reports a real PostgreSQL feature that NullDB has declined to
// implement, usually on the grounds that it might involve storing something.
func NotSupported(what string) *DBError {
	return Newf(CodeNotSupported, "0A000", "%s is not supported", what).
		WithDetail("NullDB is feature-complete with respect to nothing.").
		WithHint("Remove the feature and try again.")
}
