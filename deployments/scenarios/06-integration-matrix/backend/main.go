// Command backend is the integration-test origin used by the WasmGate stack.
//
// It serves plain web content, echoes request bodies, emits server-sent events
// and streams a chunked response, so one small container covers the transport
// cases the proxy must relay without changing.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"time"
)

func main() {
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "web")
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("X-Echo-Method", r.Method)
		_, _ = w.Write(body)
	})
	mux.HandleFunc("/mask", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("X-WG-Mask-Digits", "yes")
		_, _ = io.WriteString(w, "code 12345 end")
	})
	mux.HandleFunc("/sse", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		f, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flush", http.StatusInternalServerError)
			return
		}
		for i := 1; i <= 3; i++ {
			_, _ = fmt.Fprintf(w, "data: event%d\n\n", i)
			f.Flush()
			time.Sleep(50 * time.Millisecond)
		}
	})
	mux.HandleFunc("/chunked", func(w http.ResponseWriter, _ *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "no flush", http.StatusInternalServerError)
			return
		}
		for i := 0; i < 3; i++ {
			_, _ = fmt.Fprintf(w, "part%d", i)
			f.Flush()
		}
	})
	log.Fatal(http.ListenAndServe(":8080", mux))
}
