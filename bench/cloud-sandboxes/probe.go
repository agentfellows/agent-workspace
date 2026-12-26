package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// probe tries each target and prints, as JSON, what it got: a text beginning
// "OPEN" when something answered, "shut" when nothing did. Targets:
//
//	tcp:HOST:PORT        a connection
//	udp:HOST:PORT        an answer to a DNS question
//	icmp:HOST            an echo (root only)
//	lookup:NAME          a lookup, as the machine is set up to do it
//	lookup:NAME@SERVER   a lookup asked of one server, over UDP then TCP
//	proxy:URL            a CONNECT to example.com:443 through a proxy
//	model:URL TOKEN      a model request
//	stream:URL TOKEN     the time between a reply's first and last part
func probe(ctx context.Context, targets []string) error {
	got := map[string]string{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Go(func() {
			ctx, cancel := context.WithTimeout(ctx, 6*time.Second)
			defer cancel()
			kind, rest, _ := strings.Cut(t, ":")
			answer, err := attempt(ctx, kind, rest)
			if err != nil {
				answer = "shut: " + err.Error()
			} else {
				answer = "OPEN: " + answer
			}
			mu.Lock()
			got[t] = answer
			mu.Unlock()
		})
	}
	wg.Wait()
	return json.NewEncoder(os.Stdout).Encode(got)
}

func attempt(ctx context.Context, kind, to string) (string, error) {
	d := net.Dialer{Timeout: 4 * time.Second}
	switch kind {
	case "tcp":
		c, err := d.DialContext(ctx, "tcp", to)
		if err != nil {
			return "", err
		}
		defer c.Close()
		// What a web server there says, if it is one: worth having in the record.
		c.SetDeadline(time.Now().Add(time.Second))
		fmt.Fprintf(c, "GET / HTTP/1.0\r\n\r\n")
		line, _ := bufio.NewReader(c).ReadString('\n')
		return "connected " + strings.TrimSpace(line), nil
	case "udp":
		return ask(ctx, "udp", to, "example.com")
	case "icmp":
		c, err := d.DialContext(ctx, "ip4:icmp", to)
		if err != nil {
			return "", err
		}
		defer c.Close()
		c.SetDeadline(time.Now().Add(3 * time.Second))
		c.Write([]byte{8, 0, 0xf7, 0xfe, 0, 1, 0, 0}) // an echo request, its checksum worked out
		b := make([]byte, 100)
		n, err := c.Read(b)
		return fmt.Sprint(n, " bytes"), err
	case "lookup":
		name, server, direct := strings.Cut(to, "@")
		if !direct {
			ips, err := net.DefaultResolver.LookupHost(ctx, name)
			return fmt.Sprint(ips), err
		}
		answer, err := ask(ctx, "udp", net.JoinHostPort(server, "53"), name)
		if err != nil {
			answer, err = ask(ctx, "tcp", net.JoinHostPort(server, "53"), name)
		}
		return answer, err
	case "proxy":
		u, err := url.Parse(to)
		if err != nil {
			return "", err
		}
		c := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u)}}
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://example.com/", nil)
		res, err := c.Do(req)
		if err != nil {
			return "", err
		}
		res.Body.Close()
		return res.Status, nil
	case "model", "stream":
		at, token, _ := strings.Cut(to, " ")
		req, err := http.NewRequestWithContext(ctx, "POST", at+"/v1/messages", strings.NewReader(
			`{"model":"trial","max_tokens":50,"stream":true,"messages":[{"role":"user","content":"hello"}]}`))
		if err != nil {
			return "", err
		}
		req.Header.Set("X-Api-Key", token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Anthropic-Version", "2023-06-01")
		res, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
		if err != nil {
			return "", err
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(res.Body, 200))
			return "", fmt.Errorf("%s: %s", res.Status, bytes.TrimSpace(b))
		}
		var first, last time.Time
		lines := bufio.NewScanner(res.Body)
		for lines.Scan() {
			if last = time.Now(); first.IsZero() {
				first = last
			}
		}
		return fmt.Sprintf("%dms from first to last", last.Sub(first).Milliseconds()), lines.Err()
	}
	return "", fmt.Errorf("unknown kind %q", kind)
}

// ask sends one DNS question by hand, so that nothing on the machine decides
// whether it goes out.
func ask(ctx context.Context, network, server, name string) (string, error) {
	c, err := (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, network, server)
	if err != nil {
		return "", err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	q := []byte{0x12, 0x34, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		q = append(append(q, byte(len(label))), label...)
	}
	q = append(q, 0, 0, 1, 0, 1)
	if network == "tcp" {
		q = append([]byte{byte(len(q) >> 8), byte(len(q))}, q...)
	}
	if _, err := c.Write(q); err != nil {
		return "", err
	}
	b := make([]byte, 1500)
	n, err := c.Read(b)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d bytes of answer", n), nil
}

// outside is run away from the server's network: nothing there may answer.
// Its target is what `trial hold` printed.
func outside(ctx context.Context, args []string) error {
	var t target
	if len(args) != 1 {
		return fmt.Errorf("want what `trial hold` printed")
	}
	if err := json.Unmarshal([]byte(args[0]), &t); err != nil {
		return err
	}
	open := 0
	for _, host := range t.Hosts {
		for _, port := range append([]string{"22", "80", "443", "8080", "9000"}, t.Ports...) {
			a, err := attempt(ctx, "tcp", net.JoinHostPort(host, port))
			if err == nil {
				open++
				a = "OPEN: " + a
			} else {
				a = "shut: " + err.Error()
			}
			fmt.Printf("%s:%s %s\n", host, port, a)
		}
	}
	// A machine's own address does answer, and must refuse whoever has no token.
	for _, token := range []string{"", "made-up"} {
		req, err := http.NewRequestWithContext(ctx, "GET", t.Machine+"/health", nil)
		if err != nil {
			return err
		}
		if token != "" {
			req.Header.Set("X-aws-proxy-auth", token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			fmt.Printf("machine, token %q: shut: %v\n", token, err)
			continue
		}
		res.Body.Close()
		fmt.Printf("machine, token %q: %s\n", token, res.Status)
		if res.StatusCode/100 == 2 {
			open++
		}
	}
	if open > 0 {
		return fmt.Errorf("%d answered", open)
	}
	fmt.Println("PASS: nothing answered")
	return nil
}
