package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"io"
	"iter"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/avamsi/ergo/assert"
	"github.com/openai/openai-go/v3/responses"
)

func writeJSON(w http.ResponseWriter, status int, v any) {
	b := assert.Ok(json.Marshal(v))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write(b)
}

func writeUpstreamError(w http.ResponseWriter, err error) {
	status := http.StatusBadGateway
	if se, ok := errors.AsType[statusError](err); ok {
		switch se.code {
		case http.StatusUnauthorized, http.StatusForbidden:
			// Don't let Codex mistake these for an expired session.
		default:
			if se.code >= 400 && se.code < 600 {
				status = se.code
			}
		}
	}
	writeJSON(w, status, map[string]any{
		"error": map[string]any{"code": "upstream_error", "message": err.Error()},
	})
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

func writeProviderResponse(w http.ResponseWriter, model string, stream iter.Seq2[string, error]) {
	var text strings.Builder
	for delta, err := range stream {
		if err != nil {
			writeUpstreamError(w, err)
			return
		}
		text.WriteString(delta)
	}
	var output []responses.ResponseOutputMessageParam
	if text.Len() > 0 {
		output = append(output, responses.ResponseOutputMessageParam{
			ID: "msg_" + rand.Text(),
			Content: []responses.ResponseOutputMessageContentUnionParam{{
				OfOutputText: &responses.ResponseOutputTextParam{
					// Another case of openai-go being a client SDK biting us:
					// annotations is required but tagged omitzero.
					Annotations: []responses.ResponseOutputTextAnnotationUnionParam{},
					Text:        text.String(),
				},
			}},
			Status: responses.ResponseOutputMessageStatusCompleted,
		})
	}
	// Map instead of responses.Response lets us skip unset fields.
	writeJSON(w, http.StatusOK, map[string]any{
		"id": "resp_" + rand.Text(), "created_at": time.Now().Unix(), "model": model,
		"object": "response", "output": output, "status": responses.ResponseStatusCompleted,
	})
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
	writeProviderResponse(w, req.Model, prov.stream(r.Context(), conv, req.Model))
}
