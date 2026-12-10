package domain

import (
	"fmt"
	"strings"
)

// Problem is one thing the caller must fix: where it is, a stable code, and a plain-English fix.
type Problem struct {
	Field   string `json:"field"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ErrorKind decides the HTTP status; services never pick status codes themselves.
type ErrorKind int

const (
	KindInvalid ErrorKind = iota + 1
	KindNotAuthenticated
	KindForbidden
	KindNotFound
	KindConflict
	KindUnavailable // An outside system (a vendor, the helpdesk) didn't answer; try again.
)

// Error is an expected failure the caller can act on.
type Error struct {
	Kind     ErrorKind
	Problems []Problem
}

func (e *Error) Error() string {
	codes := make([]string, len(e.Problems))
	for i, problem := range e.Problems {
		codes[i] = problem.Code
	}
	return fmt.Sprintf("domain error %d: %s", e.Kind, strings.Join(codes, ", "))
}

func newError(kind ErrorKind, problems []Problem) *Error {
	return &Error{Kind: kind, Problems: problems}
}

func Invalid(problems ...Problem) *Error          { return newError(KindInvalid, problems) }
func NotAuthenticated(problems ...Problem) *Error { return newError(KindNotAuthenticated, problems) }
func Forbidden(problems ...Problem) *Error        { return newError(KindForbidden, problems) }
func NotFound(problems ...Problem) *Error         { return newError(KindNotFound, problems) }
func Conflict(problems ...Problem) *Error         { return newError(KindConflict, problems) }
func Unavailable(problems ...Problem) *Error      { return newError(KindUnavailable, problems) }
