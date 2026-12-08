//go:build uipreview

// Command uipreview serves the web UI with sample data and no sign-in, for
// working on its look:
//
//	go run -tags uipreview ./cmd/uipreview -listen 127.0.0.1:32499 [-setup]
package main

import (
	"flag"
	"log"
	"net/http"
	"os"

	"github.com/zab1996/clyde-instant/internal/budget"
	"github.com/zab1996/clyde-instant/internal/webui"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:32499", "address")
	setup := flag.Bool("setup", false, "show the setup wizard (setup not done)")
	flag.Parse()
	// The same request limits as the real server, so timings are honest.
	http.DefaultTransport = budget.Default.Wrap(http.DefaultTransport)
	dir, err := os.MkdirTemp("", "uipreview-*")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	h, err := webui.Preview(dir, !*setup)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("UI preview on http://%s/instant/", *listen)
	log.Fatal(http.ListenAndServe(*listen, h))
}
