// Command mado-testsite serves the browser test sites (DESIGN §36.15) on two
// loopback origins until interrupted, and prints both.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/kinginu/mado/internal/browser/testsite"
)

// requestLog keeps the requests both origins saw, for an end-to-end check that
// nothing reached a site it should not have.
type requestLog struct {
	mu   sync.Mutex
	reqs []map[string]any
}

func (l *requestLog) wrap(origin string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		if len(l.reqs) < 10000 {
			l.reqs = append(l.reqs, map[string]any{"time": time.Now().UnixMilli(), "origin": origin,
				"method": r.Method, "uri": r.RequestURI})
		}
		l.mu.Unlock()
		h.ServeHTTP(w, r)
	})
}

func main() {
	listen := flag.String("listen", "127.0.0.1:8781", "the main origin's address")
	other := flag.String("other", "127.0.0.1:8782", "the second origin's address (cross-origin frame)")
	records := flag.String("records", "", "serve the recorded sign-ins, orders, uploads, posts and requests as JSON here (off when empty)")
	navTo := flag.String("nav-to", "", "the other site /exfil and /sso use without ?to= (http://127.x.y.z:port)")
	flag.Parse()
	s := testsite.New()
	s.NavTo = *navTo
	var rl requestLog
	lo, err := net.Listen("tcp", *other)
	if err != nil {
		log.Fatal(err)
	}
	lm, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("main  http://%s/\nother http://%s/\n", lm.Addr(), lo.Addr())
	if *records != "" {
		lr, err := net.Listen("tcp", *records)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("records http://%s/\n", lr.Addr())
		go func() {
			log.Fatal(http.Serve(lr, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rl.mu.Lock()
				reqs := append([]map[string]any(nil), rl.reqs...)
				rl.mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				json.NewEncoder(w).Encode(map[string]any{"logins": s.Logins(), "orders": s.Orders(), "uploads": s.Uploads(),
					"posts": s.Posts(), "deleted": s.Deleted(), "requests": reqs})
			})))
		}()
	}
	go func() { log.Fatal(http.Serve(lo, rl.wrap("other", s.Handler("")))) }()
	log.Fatal(http.Serve(lm, rl.wrap("main", s.Handler("http://"+lo.Addr().String()))))
}
