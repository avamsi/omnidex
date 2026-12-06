package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"net/http/httputil"
	"net/url"

	"github.com/avamsi/ergo/assert"
)

var (
	port     = flag.Int("port", 6664, "port to listen on")
	codexURL = assert.Ok(url.Parse("https://chatgpt.com/backend-api/codex"))
)

func main() {
	flag.Parse()
	var (
		codex = &httputil.ReverseProxy{
			Rewrite:       func(r *httputil.ProxyRequest) { r.SetURL(codexURL) },
			FlushInterval: -1,
		}
		responses = newResponsesHandler(codex)
		p         provider
		err       error
	)
	if p, err = newGemini(context.Background()); err != nil {
		slog.Warn("gemini disabled", "err", err)
		p = unavailableProvider{err}
	}
	responses.register(p, "gemini-4-neon", "gemini-4-carbon")
	mux := http.NewServeMux()
	mux.Handle("POST /responses", responses)
	mux.Handle("/", codex)
	log.Fatal(http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", *port), mux))
}
