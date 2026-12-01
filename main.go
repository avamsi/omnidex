package main

import (
	"flag"
	"fmt"
	"log"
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
	proxy := &httputil.ReverseProxy{
		Rewrite:       func(r *httputil.ProxyRequest) { r.SetURL(codexURL) },
		FlushInterval: -1,
	}
	log.Fatal(http.ListenAndServe(fmt.Sprintf("127.0.0.1:%d", *port), proxy))
}
