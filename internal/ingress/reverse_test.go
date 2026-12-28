package ingress

import (
	"fmt"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/hedioum/Hedioum-Pool-Tunnel/config"
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/mimic"
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/pool"
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/reverse"
)

func TestReverseProxyUsesAllowlistedClientAddress(t *testing.T) {
	node := config.ForeignNode{
		Alias: "reverse",
		ReverseListener: &config.ReverseListener{
			Bind: "127.0.0.1:0", Allow: "192.0.2.31/32",
			Token: "local integration test secret for reverse only", ProxyProtocol: true,
		},
	}
	manager := pool.NewHubManager()
	t.Cleanup(manager.Close)
	manager.RegisterNode(node, nil)
	listener, err := bindReverse(node, manager, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go listener.serve()

	dial := func(source string) net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", listener.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(2 * time.Second))
		if _, err := fmt.Fprintf(c, "PROXY TCP4 %s 127.0.0.1 50000 443\r\n", source); err != nil {
			t.Fatal(err)
		}
		return c
	}
	rejected := dial("192.0.2.32")
	if _, err := rejected.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("unexpected result for a disallowed client: %v", err)
	}

	allowed := dial("192.0.2.31")
	client := &mimic.TLSClient{Token: node.ReverseListener.Token, ServerName: "localhost"}
	secure, err := client.Dial(allowed)
	if err != nil {
		t.Fatal(err)
	}
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	session, err := yamux.Server(secure, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	deadline := time.AfterFunc(5*time.Second, func() { session.Close() })
	defer deadline.Stop()
	control, err := session.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	var marker [1]byte
	if _, err := io.ReadFull(control, marker[:]); err != nil || marker[0] != reverse.Admitted {
		t.Fatalf("allowlisted client did not get an admitted pipe: %v %v", marker, err)
	}
}

func TestReverseListenerAdmissionAndStreams(t *testing.T) {
	node := config.ForeignNode{
		Alias: "reverse", MinConnections: 1, MaxConnections: 1,
		ReverseListener: &config.ReverseListener{
			Bind: "127.0.0.1:0", Allow: "127.0.0.1/32",
			Token: "local integration test secret for reverse only",
		},
	}
	manager := pool.NewHubManager()
	t.Cleanup(manager.Close)
	manager.RegisterNode(node, nil)
	listener, err := bindReverse(node, manager, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go listener.serve()

	dial := func() *yamux.Session {
		t.Helper()
		raw, err := net.DialTimeout("tcp", listener.Addr().String(), 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { raw.Close() })
		client := &mimic.TLSClient{Token: node.ReverseListener.Token, ServerName: "localhost"}
		secure, err := client.Dial(raw)
		if err != nil {
			t.Fatal(err)
		}
		cfg := yamux.DefaultConfig()
		cfg.EnableKeepAlive = false
		session, err := yamux.Server(secure, cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { session.Close() })
		timeout := time.AfterFunc(5*time.Second, func() { session.Close() })
		t.Cleanup(func() { timeout.Stop() })
		return session
	}
	admit := func(session *yamux.Session) {
		t.Helper()
		stream, err := session.AcceptStream()
		if err != nil {
			t.Fatal(err)
		}
		var marker [1]byte
		if _, err := io.ReadFull(stream, marker[:]); err != nil || marker[0] != reverse.Admitted {
			t.Fatalf("missing admission signal: %v %v", marker, err)
		}
	}
	admit(dial()) // UDP
	admit(dial()) // UDP
	foreign := dial()
	admit(foreign) // TCP
	excess := dial()
	if stream, err := excess.AcceptStream(); err == nil {
		var marker [1]byte
		if _, err := io.ReadFull(stream, marker[:]); err == nil {
			t.Fatalf("full pool returned control signal %v", marker)
		}
	}
	stream, err := manager.GetStreamTCP(node.Alias)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	peer, err := foreign.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	if _, err := stream.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	var data [2]byte
	if _, err := io.ReadFull(peer, data[:]); err != nil || string(data[:]) != "ok" {
		t.Fatalf("stream data = %q, error = %v", data, err)
	}
}
