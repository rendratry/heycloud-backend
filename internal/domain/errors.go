package domain

import "fmt"

type ErrorKind int

const (
	KindInvalid ErrorKind = iota
	KindUnauthorized
	KindForbidden
	KindNotFound
	KindConflict
	KindUpstream
	KindUnavailable
	KindLimited
)

// Error is safe to show to API callers. Any other error becomes a generic 500.
type Error struct {
	Kind    ErrorKind
	Code    string
	Message string
}

func (e *Error) Error() string { return e.Message }

func E(kind ErrorKind, code, format string, args ...any) *Error {
	return &Error{Kind: kind, Code: code, Message: fmt.Sprintf(format, args...)}
}

func NotFound(what string) *Error {
	return E(KindNotFound, "not_found", "%s not found", what)
}
