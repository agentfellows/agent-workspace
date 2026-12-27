package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

const microvms = "/2025-09-09/microvms"

// standin is the half of AWS that floci does not have: it passes every call on
// to floci, and where floci only writes down that a machine runs, it starts
// one, a Docker container. It gives out the tokens, answers at each machine's
// address, and holds the network as the connector's security group would. A
// machine started without the connector gets the whole internet, as on AWS.
//
// It is written from AWS's pages. What they leave out or we misread, it gets
// wrong too.
func standin(ctx context.Context) error {
	floci, err := url.Parse(env("STANDIN_FLOCI", "http://floci:4566"))
	if err != nil {
		return err
	}
	s := &awsHalf{network: os.Getenv("STANDIN_NETWORK"), image: os.Getenv("STANDIN_IMAGE"), server: os.Getenv("STANDIN_SERVER_IP"),
		self: os.Getenv("STANDIN_IP"), dnsOpen: os.Getenv("STANDIN_DNS") == "open", machines: map[string]*box{}}
	rp := httputil.NewSingleHostReverseProxy(floci)
	rp.ModifyResponse = s.answer
	mux := http.NewServeMux()
	mux.Handle("/", rp)
	mux.HandleFunc("POST "+microvms+"/{id}/auth-token", s.giveToken)
	mux.HandleFunc("GET /canary/{word}", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !strings.Contains(s.lookedUp.String(), r.PathValue("word")) {
			http.NotFound(w, r)
		}
	})
	go s.nameServer()
	srv := &http.Server{Addr: ":4566", Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && r.URL.Path == microvms { // kept for answer, which needs what was asked
			b, _ := io.ReadAll(r.Body)
			r.Body = io.NopCloser(bytes.NewReader(b))
			r = r.WithContext(context.WithValue(r.Context(), askedKey{}, b))
		}
		mux.ServeHTTP(w, r)
	})}
	go func() { <-ctx.Done(); srv.Close() }()
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

type askedKey struct{}

type awsHalf struct {
	network, image, server, self string
	dnsOpen                      bool
	mu                           sync.Mutex
	machines                     map[string]*box
	lookedUp                     strings.Builder
}

type box struct {
	ip, endpoint string
	ln           net.Listener
	tokens       map[string]token
}

type token struct {
	ports   []struct{ Port int }
	expires time.Time
}

func dockerCmd(args ...string) (string, error) {
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		err = fmt.Errorf("docker %s: %w: %s", args[0], err, bytes.TrimSpace(out))
	}
	return strings.TrimSpace(string(out)), err
}

// answer looks at what floci says on its way back, and does what it only says.
func (s *awsHalf) answer(res *http.Response) error {
	r := res.Request
	rest, about := strings.CutPrefix(r.URL.Path, microvms)
	if !about || res.StatusCode != http.StatusOK {
		return nil
	}
	id := strings.TrimPrefix(rest, "/")
	if r.Method == "DELETE" {
		s.mu.Lock()
		if b := s.machines[id]; b != nil {
			b.ln.Close()
			delete(s.machines, id)
		}
		s.mu.Unlock()
		_, err := dockerCmd("rm", "-f", "aw-trial-"+id)
		return err
	}
	if id == "" && r.Method != "POST" {
		return nil // a list has no addresses
	}
	var body map[string]any
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		return err
	}
	id, _ = body["microvmId"].(string)
	if r.Method == "POST" {
		var asked struct{ EgressNetworkConnectors []string }
		b, _ := r.Context().Value(askedKey{}).([]byte)
		_ = json.Unmarshal(b, &asked)
		closed := len(asked.EgressNetworkConnectors) == 1 && !strings.Contains(asked.EgressNetworkConnectors[0], ":aws-network-connector:")
		if err := s.begin(id, closed); err != nil {
			return err
		}
	}
	s.mu.Lock()
	if b := s.machines[id]; b != nil {
		body["endpoint"] = b.endpoint
	}
	s.mu.Unlock()
	b, _ := json.Marshal(body)
	res.Body, res.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	res.Header.Set("Content-Length", strconv.Itoa(len(b)))
	return nil
}

func (s *awsHalf) begin(id string, closed bool) error {
	name := "aw-trial-" + id
	if _, err := dockerCmd("run", "-d", "--name", name, "--label", "aw-trial=1", "--network", s.network, "--dns", s.self,
		"--memory", "2g", "--pids-limit", "512", "--cap-add", env("STANDIN_CAPS", "CHOWN"), s.image); err != nil {
		return err
	}
	ip, err := dockerCmd("inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", name)
	if err != nil {
		return err
	}
	if closed {
		rules := []string{
			"iptables -A OUTPUT -o lo ! -d 127.0.0.11 -j ACCEPT",
			"iptables -A OUTPUT -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT",
			fmt.Sprintf("iptables -A OUTPUT -p tcp -d %s --dport %d:%d -j ACCEPT", s.server, firstPort, lastPort),
			"iptables -A OUTPUT -j DROP",
		}
		if s.dnsOpen { // AWS's security groups let its own DNS through
			rules = append([]string{"iptables -A OUTPUT -d 127.0.0.11 -j ACCEPT",
				"iptables -A OUTPUT -p udp -d " + s.self + " --dport 53 -j ACCEPT"}, rules...)
		}
		if _, err := dockerCmd("run", "--rm", "--network", "container:"+name, "--cap-add", "NET_ADMIN", "--entrypoint", "sh", s.image,
			"-c", strings.Join(rules, " && ")); err != nil {
			return err
		}
	}
	ln, err := net.Listen("tcp", s.self+":0")
	if err != nil {
		return err
	}
	b := &box{ip: ip, endpoint: os.Getenv("STANDIN_SCHEME") + ln.Addr().String(), ln: ln, tokens: map[string]token{}}
	s.mu.Lock()
	s.machines[id] = b
	s.mu.Unlock()
	go http.Serve(ln, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.enter(b, w, r) }))
	return nil
}

func (s *awsHalf) giveToken(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		ExpirationInMinutes int
		AllowedPorts        []struct{ Port int }
	}
	_ = json.NewDecoder(r.Body).Decode(&asked)
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.machines[r.PathValue("id")]
	if b == nil {
		http.NotFound(w, r)
		return
	}
	t := rand.Text()
	b.tokens[t] = token{asked.AllowedPorts, time.Now().Add(time.Duration(asked.ExpirationInMinutes) * time.Minute)}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"authToken": map[string]string{"X-aws-proxy-auth": t}})
}

// enter is a machine's address: it lets in whoever has a token for the port.
func (s *awsHalf) enter(b *box, w http.ResponseWriter, r *http.Request) {
	port, err := strconv.Atoi(r.Header.Get("X-aws-proxy-port"))
	if err != nil {
		port = 8080
	}
	s.mu.Lock()
	t, ok := b.tokens[r.Header.Get("X-aws-proxy-auth")]
	s.mu.Unlock()
	if ok = ok && time.Now().Before(t.expires); ok {
		ok = false
		for _, p := range t.ports {
			ok = ok || p.Port == port
		}
	}
	if !ok {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	rp := &httputil.ReverseProxy{FlushInterval: -1, Rewrite: func(p *httputil.ProxyRequest) {
		p.SetURL(&url.URL{Scheme: "http", Host: net.JoinHostPort(b.ip, strconv.Itoa(port))})
		for k := range p.Out.Header {
			if strings.HasPrefix(k, "X-Aws-Proxy-") {
				p.Out.Header.Del(k)
			}
		}
	}}
	rp.ServeHTTP(w, r)
}

// nameServer answers every name, and writes down which were asked.
func (s *awsHalf) nameServer() {
	c, err := net.ListenPacket("udp", s.self+":53")
	if err != nil {
		fmt.Fprintln(os.Stderr, "name server:", err)
		return
	}
	b := make([]byte, 1500)
	for {
		n, from, err := c.ReadFrom(b)
		if err != nil {
			return
		}
		if n < 17 {
			continue
		}
		end := 12
		var name []string
		for end < n && b[end] != 0 && end+1+int(b[end]) < n {
			name = append(name, string(b[end+1:end+1+int(b[end])]))
			end += 1 + int(b[end])
		}
		if end+5 > n {
			continue
		}
		s.mu.Lock()
		s.lookedUp.WriteString(strings.ToLower(strings.Join(name, ".")) + "\n")
		s.mu.Unlock()
		reply := append([]byte{b[0], b[1], 0x81, 0x80, 0, 1, 0, 1, 0, 0, 0, 0}, b[12:end+5]...)
		reply = append(reply, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 1, 0, 4, 192, 0, 2, 1) // an address kept for examples
		c.WriteTo(reply, from)
	}
}
