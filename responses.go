package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/avamsi/ergo/assert"
	"github.com/openai/openai-go/v3/responses"
)

type responseError struct {
	Code    responses.ResponseErrorCode `json:"code"`
	Message string                      `json:"message"`
	status  int
}

func newResponseError(err error) responseError {
	var (
		code   = responses.ResponseErrorCodeServerError
		status = http.StatusBadGateway
	)
	if se, ok := errors.AsType[statusError](err); ok {
		switch se.code {
		case http.StatusUnauthorized, http.StatusForbidden:
			// Don't let Codex mistake these for an expired session.
		case http.StatusTooManyRequests:
			code, status = responses.ResponseErrorCodeRateLimitExceeded, se.code
		default:
			if se.code >= 400 && se.code < 600 {
				status = se.code
			}
		}
	}
	return responseError{code, err.Error(), status}
}

func (e responseError) writeHTTP(w http.ResponseWriter) {
	b := assert.Ok(json.Marshal(map[string]any{"error": e}))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(e.status)
	_, _ = w.Write(b)
}

func extractParts(c responses.EasyInputMessageContentUnionParam) []string {
	if c.OfString.Valid() {
		if c.OfString.Value == "" {
			return nil
		}
		return []string{c.OfString.Value}
	}
	// openai-go is a client SDK, but we're using it on the server side:
	// output_text blocks also decode into EasyInputMessageParam (which only
	// exposes input_* fields), so round-trip through JSON to read text from both.
	var items []struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(assert.Ok(json.Marshal(c)), &items); err != nil {
		slog.Warn("unmarshal message content", "err", err)
		return nil
	}
	var parts []string
	for _, it := range items {
		if it.Text != "" {
			parts = append(parts, it.Text)
		}
	}
	return parts
}

func normalizeConversation(
	instructions string, items []responses.ResponseInputItemUnionParam,
) conversation {
	var conv conversation
	if strings.TrimSpace(instructions) != "" {
		conv.add(roleSystem, instructions)
	}
	for _, it := range items {
		m := it.OfMessage
		if m == nil {
			continue
		}
		r := roleUser
		switch m.Role {
		case responses.EasyInputMessageRoleSystem, responses.EasyInputMessageRoleDeveloper:
			// Unlike Claude and Gemini, OpenAI's system/developer messages can
			// appear anywhere in the context (not just at the top); keep
			// mid-thread ones in place as user turns.
			if n := len(conv); n == 0 || conv[n-1].role == roleSystem {
				r = roleSystem
			}
		case responses.EasyInputMessageRoleAssistant:
			r = roleAssistant
		}
		conv.add(r, extractParts(m.Content)...)
	}
	return conv
}

func outputMessage(
	id, text string, status responses.ResponseOutputMessageStatus,
) responses.ResponseOutputMessageParam {
	// Another case of openai-go being a client SDK biting us:
	// content is required but tagged omitzero.
	content := []responses.ResponseOutputMessageContentUnionParam{}
	if text != "" {
		content = append(content, responses.ResponseOutputMessageContentUnionParam{
			OfOutputText: &responses.ResponseOutputTextParam{
				// Similar to above, annotations is required but tagged omitzero.
				Annotations: []responses.ResponseOutputTextAnnotationUnionParam{},
				Text:        text,
			},
		})
	}
	return responses.ResponseOutputMessageParam{ID: id, Content: content, Status: status}
}

type eventEmitter struct {
	responseID, model string
	createdAt         int64
	yield             func(map[string]any) bool

	seq       int64
	messageID string
	text      strings.Builder
}

func (e *eventEmitter) emit(event string, data map[string]any) bool {
	data["type"], data["sequence_number"] = event, e.seq
	e.seq++
	return e.yield(data)
}

func (e *eventEmitter) emitResponse(
	event string, status responses.ResponseStatus, out []responses.ResponseOutputMessageParam, err error,
) bool {
	// Map instead of responses.Response lets us skip unset fields.
	m := map[string]any{
		"id": e.responseID, "created_at": e.createdAt, "model": e.model,
		"object": "response", "output": out, "status": status,
	}
	if err != nil {
		m["error"] = newResponseError(err)
	}
	return e.emit(event, map[string]any{"response": m})
}

func (e *eventEmitter) emitText(delta string) bool {
	assert.True(delta != "", "empty text delta")
	if e.messageID == "" {
		e.messageID = "msg_" + rand.Text()
		item := outputMessage(e.messageID, "", responses.ResponseOutputMessageStatusInProgress)
		// responses.ResponseOutputItemAddedEvent
		if !e.emit("response.output_item.added", map[string]any{"item": item, "output_index": 0}) {
			return false
		}
	}
	e.text.WriteString(delta)
	// responses.ResponseTextDeltaEvent
	return e.emit("response.output_text.delta", map[string]any{
		"content_index": 0, "delta": delta, "item_id": e.messageID, "output_index": 0,
	})
}

func (e *eventEmitter) complete() {
	var output []responses.ResponseOutputMessageParam
	if e.messageID != "" {
		item := outputMessage(e.messageID, e.text.String(), responses.ResponseOutputMessageStatusCompleted)
		// responses.ResponseOutputItemDoneEvent
		if !e.emit("response.output_item.done", map[string]any{"item": item, "output_index": 0}) {
			return
		}
		output = append(output, item)
	}
	e.emitResponse("response.completed", responses.ResponseStatusCompleted, output, nil)
}

func responseEvents(model string, stream iter.Seq2[string, error]) (iter.Seq[map[string]any], error) {
	// Peek at the first item so pre-stream errors return before headers are sent.
	var (
		next, stop     = iter.Pull2(stream)
		delta, err, ok = next()
	)
	if err != nil {
		stop()
		return nil, err
	}
	return func(yield func(map[string]any) bool) {
		defer stop()
		e := eventEmitter{
			responseID: "resp_" + rand.Text(), model: model, createdAt: time.Now().Unix(), yield: yield,
		}
		if !e.emitResponse("response.created", responses.ResponseStatusInProgress, nil, nil) {
			return
		}
		for ; ok; delta, err, ok = next() {
			if err != nil {
				e.emitResponse("response.failed", responses.ResponseStatusFailed, nil, err)
				return
			}
			if !e.emitText(delta) {
				return
			}
		}
		e.complete()
	}, nil
}

func writeSSE(w http.ResponseWriter, events iter.Seq[map[string]any]) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	rc := http.NewResponseController(w)
	for ev := range events {
		_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev["type"], assert.Ok(json.Marshal(ev)))
		if err != nil || rc.Flush() != nil {
			return
		}
	}
}

type responsesHandler struct {
	providers map[string]provider
	fallback  http.Handler
}

func newResponsesHandler(fallback http.Handler) *responsesHandler {
	return &responsesHandler{map[string]provider{}, fallback}
}

func (h *responsesHandler) register(prov provider, models ...string) {
	for _, m := range models {
		h.providers[m] = prov
	}
}

func (h *responsesHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var (
		hdr struct {
			Model string `json:"model"`
		}
		prov provider
	)
	if err := json.Unmarshal(raw, &hdr); err != nil {
		slog.Warn("unmarshal /responses header", "err", err)
	} else {
		prov = h.providers[hdr.Model]
	}
	if prov == nil {
		r.Body = io.NopCloser(bytes.NewReader(raw))
		r.ContentLength = int64(len(raw))
		h.fallback.ServeHTTP(w, r)
		return
	}
	var req responses.ResponseNewParams
	if err := json.Unmarshal(raw, &req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	conv := normalizeConversation(req.Instructions.Value, req.Input.OfInputItemList)
	events, err := responseEvents(req.Model, prov.stream(r.Context(), conv, req.Model))
	if err != nil {
		newResponseError(err).writeHTTP(w)
		return
	}
	writeSSE(w, events)
}
