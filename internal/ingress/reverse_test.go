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
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/tunproto"
)

func TestReverseSpeedtestStopsWithoutWaitingForRemoteEOF(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	go func() {
		if _, err := tunproto.ReadStreamType(server); err != nil {
			return
		}
		if _, _, err := tunproto.ReadSpeedtestHeader(server); err != nil {
			return
		}
		for {
			if _, err := server.Write([]byte("continuous test data")); err != nil {
				return
			}
		}
	}()
	start := time.Now()
	mbps, err := measureReverseSpeedtest(client, tunproto.SpeedDown, 1)
	if err != nil || mbps <= 0 || time.Since(start) > 3*time.Second {
		t.Fatalf("speedtest did not finish its sample: %.2f Mbps, %v, %s", mbps, err, time.Since(start))
	}
}

func TestReverseSharedProxyKeepsTokensAndSourceAddressesSeparate(t *testing.T) {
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
	other := config.ForeignNode{
		Alias: "second",
		ReverseListener: &config.ReverseListener{
			Bind: "127.0.0.1:0", Allow: "192.0.2.33/32",
			Token: "a different reverse test secret", ProxyProtocol: true,
		},
	}
	manager.RegisterNode(other, nil)
	listener, err := bindReverseGroup([]config.ForeignNode{node, other}, manager, t.TempDir())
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

	authenticate := func(source, token string) *yamux.Session {
		t.Helper()
		client := &mimic.TLSClient{Token: token, ServerName: "localhost"}
		secure, err := client.Dial(dial(source))
		if err != nil {
			t.Fatal(err)
		}
		cfg := yamux.DefaultConfig()
		cfg.EnableKeepAlive = false
		session, err := yamux.Server(secure, cfg)
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.AfterFunc(5*time.Second, func() { session.Close() })
		t.Cleanup(func() { deadline.Stop(); session.Close() })
		return session
	}
	wrongSource := authenticate("192.0.2.31", other.ReverseListener.Token)
	if stream, err := wrongSource.AcceptStream(); err == nil {
		stream.Close()
		t.Fatal("the first node's source address gained access to the other node's pool")
	}
	session := authenticate("192.0.2.33", other.ReverseListener.Token)
	control, err := session.AcceptStream()
	if err != nil {
		t.Fatal(err)
	}
	var marker [1]byte
	if _, err := io.ReadFull(control, marker[:]); err != nil || marker[0] != reverse.Admitted {
		t.Fatalf("allowlisted client did not get an admitted pipe: %v %v", marker, err)
	}
	if manager.GetStats(node.Alias).ActiveConns != 0 || manager.GetStats(other.Alias).ActiveConns != 1 {
		t.Fatal("the authenticated pipe did not land in the matching node's pool")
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
	listener, err := bindReverseGroup([]config.ForeignNode{node}, manager, t.TempDir())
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
	admit := func(session *yamux.Session) *yamux.Stream {
		t.Helper()
		stream, err := session.AcceptStream()
		if err != nil {
			t.Fatal(err)
		}
		var marker [1]byte
		if _, err := io.ReadFull(stream, marker[:]); err != nil || marker[0] != reverse.Admitted {
			t.Fatalf("missing admission signal: %v %v", marker, err)
		}
		return stream
	}
	admit(dial()) // UDP
	admit(dial()) // UDP
	foreign := dial()
	control := admit(foreign) // TCP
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

	localRequest := func(req reverseControlRequest) *reverseControlReply {
		t.Helper()
		client, server := net.Pipe()
		t.Cleanup(func() { client.Close() })
		client.SetDeadline(time.Now().Add(4 * time.Second))
		go handleReverseControl(server, manager)
		if err := tunproto.WriteJSON(client, req); err != nil {
			t.Fatal(err)
		}
		var reply reverseControlReply
		if err := tunproto.ReadJSON(client, &reply); err != nil {
			t.Fatal(err)
		}
		return &reply
	}
	served := make(chan error, 1)
	go func() {
		s, err := foreign.AcceptStream()
		if err == nil {
			defer s.Close()
			_, err = tunproto.ReadStreamType(s)
			if err == nil {
				_, _, err = tunproto.ReadSpeedtestHeader(s)
			}
			if err == nil {
				// Keep the fixture open long enough to measure on coarse clocks.
				time.Sleep(20 * time.Millisecond)
				_, err = s.Write([]byte("speedtest data"))
			}
		}
		served <- err
	}()
	reply := localRequest(reverseControlRequest{Node: node.Alias, Direction: tunproto.SpeedDown, Seconds: 1})
	if reply.Error != "" || reply.Mbps <= 0 {
		t.Fatalf("speedtest through the reverse pool: %+v", reply)
	}
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	reply = localRequest(reverseControlRequest{Node: node.Alias, Retire: true})
	if reply.Error != "" {
		t.Fatal(reply.Error)
	}
	var marker [1]byte
	if _, err := io.ReadFull(control, marker[:]); err != nil || marker[0] != reverse.Retiring {
		t.Fatalf("missing retirement signal: %v %v", marker, err)
	}
	admit(dial())
	if _, err := stream.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(peer, data[:]); err != nil || string(data[:]) != "ok" {
		t.Fatalf("previous stream after replacement = %q, error = %v", data, err)
	}
}
