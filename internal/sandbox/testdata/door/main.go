// Command door passes connections on: door <port> <host:port> [...]. It is the
// test's only way from a closed Docker network to an edge in aw's process.
// busybox's nc can do the same, but drops a connection now and then.
package main

import (
	"io"
	"log"
	"net"
	"os"
)

func main() {
	for a := os.Args[1:]; len(a) >= 2; a = a[2:] {
		ln, err := net.Listen("tcp", ":"+a[0])
		if err != nil {
			log.Fatal(err)
		}
		go serve(ln, a[1])
	}
	log.Print("ready")
	select {}
}

func serve(ln net.Listener, to string) {
	for {
		c, err := ln.Accept()
		if err != nil {
			log.Fatal(err)
		}
		go func() {
			defer c.Close()
			up, err := net.Dial("tcp", to)
			if err != nil {
				log.Print(err)
				return
			}
			defer up.Close()
			go func() {
				_, _ = io.Copy(up, c)
				_ = up.(*net.TCPConn).CloseWrite()
			}()
			_, _ = io.Copy(c, up)
		}()
	}
}
