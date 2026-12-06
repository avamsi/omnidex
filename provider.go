package main

import (
	"context"
	"iter"
	"net/http"
)

type statusError struct {
	error
	code int
}

func (e statusError) Unwrap() error { return e.error }

type role string

const (
	roleSystem    role = "system"
	roleUser      role = "user"
	roleAssistant role = "assistant"
)

type turn struct {
	role  role
	parts []string
}

type conversation []turn

func (c *conversation) add(r role, parts ...string) {
	if len(parts) == 0 {
		return
	}
	if n := len(*c); n > 0 && (*c)[n-1].role == r {
		(*c)[n-1].parts = append((*c)[n-1].parts, parts...)
		return
	}
	*c = append(*c, turn{r, parts})
}

type provider interface {
	stream(ctx context.Context, conv conversation, model string) iter.Seq2[string, error]
}

type unavailableProvider struct{ error }

func (p unavailableProvider) stream(context.Context, conversation, string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		yield("", statusError{p.error, http.StatusServiceUnavailable})
	}
}
