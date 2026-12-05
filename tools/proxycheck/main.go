// Command proxycheck is a local proxy for checking that a tool sends its
// traffic through one, before the tool is given a rule in internal/proxy.
//
// It speaks HTTP (CONNECT and plain requests) on one port and SOCKS5 on
// another, and prints every destination it is asked for:
//
//	go run ./tools/proxycheck              # passes traffic on
//	go run ./tools/proxycheck -refuse      # prints the request, then refuses it
//
// Check a tool both ways. With the first, the tool must work and its requests
// must be printed. With the second, the tool must find nothing: a tool that
// still gets results has gone around the proxy.
//
// A line starting "socks5-ip" means the tool looked the name up itself and
// gave the proxy an address; "socks5-name" means it left the lookup to the
// proxy.
package main

import (
	"bufio"
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"
)

var (
	refuse bool
	mu     sync.Mutex
)

// seen prints one request.
func seen(how, dest string) {
	mu.Lock()
	defer mu.Unlock()
	fmt.Println(how, dest)
}

// pipe copies both ways until either side is done.
func pipe(a, b net.Conn) {
	done := make(chan struct{}, 2)
	go func() { io.Copy(a, b); done <- struct{}{} }()
	go func() { io.Copy(b, a); done <- struct{}{} }()
	<-done
	a.Close()
	b.Close()
}

const (
	forbidden  = "HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n"
	badGateway = "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n"
)

func serveHTTP(c net.Conn) {
	defer c.Close()
	req, err := http.ReadRequest(bufio.NewReader(c))
	if err != nil {
		return
	}
	if req.Method == http.MethodConnect {
		seen("http-connect", req.Host)
		if refuse {
			io.WriteString(c, forbidden)
			return
		}
		up, err := net.DialTimeout("tcp", req.Host, 15*time.Second)
		if err != nil {
			io.WriteString(c, badGateway)
			return
		}
		io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		pipe(c, up)
		return
	}
	seen("http-plain", req.URL.String())
	if refuse {
		io.WriteString(c, forbidden)
		return
	}
	host := req.URL.Host
	if _, _, err := net.SplitHostPort(host); err != nil {
		host = net.JoinHostPort(host, "80")
	}
	up, err := net.DialTimeout("tcp", host, 15*time.Second)
	if err != nil {
		io.WriteString(c, badGateway)
		return
	}
	defer up.Close()
	req.RequestURI = ""
	req.Header.Del("Proxy-Connection")
	req.Close = true
	if err := req.Write(up); err != nil {
		return
	}
	io.Copy(c, up)
}

// SOCKS5 replies: version, status, reserved, then an empty IPv4 address.
var (
	socksOK      = []byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	socksRefused = []byte{5, 2, 0, 1, 0, 0, 0, 0, 0, 0}
	socksFailed  = []byte{5, 5, 0, 1, 0, 0, 0, 0, 0, 0}
)

func serveSOCKS(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	read := func(n int) []byte {
		b := make([]byte, n)
		if _, err := io.ReadFull(c, b); err != nil {
			return nil
		}
		return b
	}
	// Greeting: version and the sign-in methods offered. None is asked for.
	head := read(2)
	if head == nil || head[0] != 5 || read(int(head[1])) == nil {
		return
	}
	c.Write([]byte{5, 0})
	// Request: version, command (1 is connect), reserved, address type.
	req := read(4)
	if req == nil || req[1] != 1 {
		return
	}
	var host, how string
	switch req[3] {
	case 1, 4:
		size := 4
		if req[3] == 4 {
			size = 16
		}
		b := read(size)
		if b == nil {
			return
		}
		host, how = net.IP(b).String(), "socks5-ip"
	case 3:
		n := read(1)
		if n == nil {
			return
		}
		b := read(int(n[0]))
		if b == nil {
			return
		}
		host, how = string(b), "socks5-name"
	default:
		return
	}
	port := read(2)
	if port == nil {
		return
	}
	dest := net.JoinHostPort(host, strconv.Itoa(int(binary.BigEndian.Uint16(port))))
	seen(how, dest)
	if refuse {
		c.Write(socksRefused)
		return
	}
	up, err := net.DialTimeout("tcp", dest, 15*time.Second)
	if err != nil {
		c.Write(socksFailed)
		return
	}
	c.Write(socksOK)
	c.SetDeadline(time.Time{})
	pipe(c, up)
}

func listen(addr string, serve func(net.Conn)) {
	l, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
}

func main() {
	httpAddr := flag.String("http", "127.0.0.1:18080", "address of the HTTP proxy")
	socksAddr := flag.String("socks", "127.0.0.1:18081", "address of the SOCKS5 proxy")
	flag.BoolVar(&refuse, "refuse", false, "refuse every request after printing it")
	flag.Parse()
	listen(*httpAddr, serveHTTP)
	listen(*socksAddr, serveSOCKS)
	what := "passing traffic on"
	if refuse {
		what = "refusing every request"
	}
	fmt.Fprintf(os.Stderr, "proxycheck: http://%s and socks5h://%s, %s. Ctrl+C stops it.\n", *httpAddr, *socksAddr, what)
	select {}
}
