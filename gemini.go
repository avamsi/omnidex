package main

import (
	"context"
	"errors"
	"iter"

	"google.golang.org/genai"
)

type gemini struct{ *genai.Client }

func newGemini(ctx context.Context) (*gemini, error) {
	c, err := genai.NewClient(
		ctx,
		&genai.ClientConfig{HTTPOptions: genai.HTTPOptions{APIVersion: "v1beta"}},
	)
	if err != nil {
		return nil, err
	}
	return &gemini{c}, nil
}

func geminiRequest(conv conversation) ([]*genai.Content, *genai.GenerateContentConfig) {
	var (
		sys      []*genai.Part
		contents []*genai.Content
	)
	for _, turn := range conv {
		var parts []*genai.Part
		for _, text := range turn.parts {
			parts = append(parts, genai.NewPartFromText(text))
		}
		if turn.role == roleSystem {
			sys = append(sys, parts...)
			continue
		}
		var r genai.Role = genai.RoleUser
		if turn.role == roleAssistant {
			r = genai.RoleModel
		}
		contents = append(contents, genai.NewContentFromParts(parts, r))
	}
	var cfg *genai.GenerateContentConfig
	if len(sys) > 0 {
		cfg = &genai.GenerateContentConfig{SystemInstruction: &genai.Content{Parts: sys}}
	}
	return contents, cfg
}

func (g *gemini) stream(ctx context.Context, conv conversation, model string) iter.Seq2[string, error] {
	return func(yield func(string, error) bool) {
		contents, cfg := geminiRequest(conv)
		for chunk, err := range g.Models.GenerateContentStream(ctx, model, contents, cfg) {
			if err != nil {
				if apiErr, ok := errors.AsType[genai.APIError](err); ok {
					err = statusError{err, apiErr.Code}
				}
				yield("", err)
				return
			}
			if text := chunk.Text(); text != "" && !yield(text, nil) {
				return
			}
		}
	}
}
