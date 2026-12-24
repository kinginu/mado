package egress

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// rawUpstream answers every connection with handle (a hand-written HTTP/1.1 server,
// so the test controls the framing byte by byte).
func rawUpstream(t *testing.T, handle func(c net.Conn, br *bufio.Reader)) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				handle(c, bufio.NewReader(c))
			}()
		}
	}()
	return ln.Addr().(*net.TCPAddr).Port
}

// proxyClient is a real net/http client that talks to the proxy's Unix socket.
func proxyClient(sock string, timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: "proxy"}),
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sock)
		},
		ExpectContinueTimeout: 5 * time.Second,
		MaxIdleConnsPerHost:   1,
	}
	return &http.Client{Transport: tr, Timeout: timeout}
}

func framingProxy(t *testing.T, port int, idle time.Duration) string {
	t.Helper()
	t.Setenv(TestEnv, "1")
	r := Rules{Config: Config{Ports: []int{port}, TestAllow: []string{fmt.Sprintf("127.0.0.1:%d", port)}, IdleTimeout: idle}}
	return startProxy(t, New(r, &fakeResolver{}, ""))
}

func TestForwardCloseDelimitedResponse(t *testing.T) {
	port := rawUpstream(t, func(c net.Conn, br *bufio.Reader) {
		if _, err := http.ReadRequest(br); err != nil {
			return
		}
		io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\n\r\nuntil the end")
	})
	sock := framingProxy(t, port, time.Minute)
	cl := proxyClient(sock, 5*time.Second)
	t0 := time.Now()
	resp, err := cl.Get(fmt.Sprintf("http://127.0.0.1:%d/", port))
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || string(b) != "until the end" {
		t.Fatalf("body %q err %v after %v", b, err, time.Since(t0))
	}
	if d := time.Since(t0); d > 2*time.Second {
		t.Fatalf("a close-delimited response took %v", d)
	}
}

func TestForwardFraming(t *testing.T) {
	port := rawUpstream(t, func(c net.Conn, br *bufio.Reader) {
		for {
			req, err := http.ReadRequest(br)
			if err != nil {
				return
			}
			if req.Header.Get("Expect") != "" {
				io.WriteString(c, "HTTP/1.1 100 Continue\r\n\r\n")
			}
			body, _ := io.ReadAll(req.Body)
			switch req.URL.Path {
			case "/chunked":
				io.WriteString(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n5\r\nhello\r\n6\r\n world\r\n0\r\n\r\n")
			case "/head":
				io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\n")
			case "/204":
				io.WriteString(c, "HTTP/1.1 204 No Content\r\n\r\n")
			case "/304":
				io.WriteString(c, "HTTP/1.1 304 Not Modified\r\nETag: \"x\"\r\n\r\n")
			case "/continue":
				fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
			case "/big":
				// 64 MiB, streamed: the client must see bytes long before the end.
				io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 67108864\r\n\r\n")
				chunk := make([]byte, 1<<20)
				for range 64 {
					if _, err := c.Write(chunk); err != nil {
						return
					}
				}
			case "/stall":
				io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 1000\r\n\r\npartial")
				time.Sleep(10 * time.Second)
				return
			}
		}
	})
	sock := framingProxy(t, port, 700*time.Millisecond)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	cl := proxyClient(sock, 8*time.Second)
	get := func(method, path string, body io.Reader, hdr map[string]string) (*http.Response, string, error) {
		req, _ := http.NewRequest(method, base+path, body)
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		resp, err := cl.Do(req)
		if err != nil {
			return nil, "", err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp, string(b), err
	}
	if resp, b, err := get("GET", "/chunked", nil, nil); err != nil || b != "hello world" || resp.StatusCode != 200 {
		t.Fatalf("chunked: %q %v", b, err)
	}
	if resp, b, err := get("HEAD", "/head", nil, nil); err != nil || b != "" || resp.ContentLength != 1000 {
		t.Fatalf("head: %q %v %+v", b, err, resp)
	}
	for _, p := range []string{"/204", "/304", "/chunked"} {
		if _, _, err := get("GET", p, nil, nil); err != nil {
			t.Fatalf("%s after HEAD: %v", p, err)
		}
	}
	resp, b, err := get("POST", "/continue", strings.NewReader("payload"), map[string]string{"Expect": "100-continue"})
	if err != nil || resp.StatusCode != 200 || b != "payload" {
		t.Fatalf("100-continue: %+v %q %v", resp, b, err)
	}

	t0 := time.Now()
	req, _ := http.NewRequest("GET", base+"/big", nil)
	r, err := cl.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	first := time.Since(t0)
	n, err := io.Copy(io.Discard, r.Body)
	r.Body.Close()
	if err != nil || n != 64<<20 {
		t.Fatalf("big: %d %v", n, err)
	}
	if total := time.Since(t0); first > total/2 && total > 200*time.Millisecond {
		t.Fatalf("headers after %v of %v: not streamed", first, total)
	}

	t0 = time.Now()
	_, _, err = get("GET", "/stall", nil, nil)
	if err == nil {
		t.Fatal("a stalled body ended cleanly")
	}
	if d := time.Since(t0); d > 4*time.Second {
		t.Fatalf("a stalled upstream held the client for %v", d)
	}
}
