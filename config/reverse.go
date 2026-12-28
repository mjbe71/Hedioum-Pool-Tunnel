package config

import (
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"strconv"
)

func validReverseToken(token string) bool {
	key, err := hex.DecodeString(token)
	return err == nil && len(key) == 32
}

type ReverseListener struct {
	Bind          string `json:"bind"`
	Allow         string `json:"allow"`
	Token         string `json:"token"`
	ProxyProtocol bool   `json:"proxy_protocol,omitempty"`
	Advertise     string `json:"advertise,omitempty"`
	Pipes         int    `json:"pipes,omitempty"`
	MaxPipes      int    `json:"max_pipes,omitempty"`
}

type ReverseHub struct {
	Address     string `json:"address"`
	Token       string `json:"token"`
	Pipes       int    `json:"pipes"`
	MaxPipes    int    `json:"max_pipes,omitempty"`
	DialOutOnly bool   `json:"dial_out_only,omitempty"`
}

// EachReverseHub visits the original default hub and the explicitly named hubs.
func (cfg *AppConfig) EachReverseHub(visit func(name string, hub ReverseHub) error) error {
	if cfg.ReverseHub != nil {
		if err := visit("default", *cfg.ReverseHub); err != nil {
			return err
		}
	}
	for name, hub := range cfg.ReverseHubs {
		if name == "" || name == "default" {
			return fmt.Errorf("invalid named reverse hub %q", name)
		}
		if err := visit(name, hub); err != nil {
			return err
		}
	}
	return nil
}

func (cfg *AppConfig) ReverseDialOutOnly() bool {
	dialOnly := false
	_ = cfg.EachReverseHub(func(_ string, hub ReverseHub) error {
		dialOnly = dialOnly || hub.DialOutOnly
		return nil
	})
	return dialOnly
}

func checkReverseAddress(address string) (string, error) {
	host, port, err := net.SplitHostPort(address)
	n, portErr := strconv.Atoi(port)
	if err != nil || host == "" || portErr != nil || n < 1 || n > 65535 {
		return "", fmt.Errorf("reverse address must be host:port with a port in 1-65535")
	}
	return host, nil
}

// ValidateReverse rejects an invalid opt-in configuration before a daemon opens sockets.
func (cfg *AppConfig) ValidateReverse() error {
	hubTokens := make(map[string]bool)
	if err := cfg.EachReverseHub(func(name string, hub ReverseHub) error {
		if cfg.Role != "foreign" || !validReverseToken(hub.Token) || hub.Token == cfg.AuthToken || hubTokens[hub.Token] || hub.Pipes < 3 || hub.Pipes > 64 {
			return fmt.Errorf("reverse_hub requires the foreign role, a separate token and 3–64 pipes")
		}
		hubTokens[hub.Token] = true
		if hub.MaxPipes != 0 && (hub.MaxPipes < hub.Pipes || hub.MaxPipes > 64) {
			return fmt.Errorf("reverse hub %q max_pipes must be between its baseline and 64", name)
		}
		_, err := checkReverseAddress(hub.Address)
		return err
	}); err != nil {
		return err
	}
	binds := make(map[netip.AddrPort]*ReverseListener)
	tokens := make(map[string]bool)
	for _, node := range cfg.ForeignNodes {
		listener := node.ReverseListener
		if listener == nil {
			continue
		}
		if cfg.Role != "iran" || !validReverseToken(listener.Token) || listener.Token == node.AuthToken || tokens[listener.Token] {
			return fmt.Errorf("each reverse listener requires the iran role and a distinct token")
		}
		tokens[listener.Token] = true
		host, err := checkReverseAddress(listener.Bind)
		if err != nil {
			return err
		}
		ip, err := netip.ParseAddr(host)
		if err != nil || ip.IsUnspecified() || ip.IsMulticast() {
			return fmt.Errorf("reverse listener requires a specific bind IP")
		}
		if listener.ProxyProtocol && !ip.Unmap().IsLoopback() {
			return fmt.Errorf("reverse listener with PROXY protocol must bind to loopback")
		}
		addr, err := netip.ParseAddrPort(listener.Bind)
		if err != nil {
			return fmt.Errorf("invalid reverse bind address")
		}
		if prior := binds[addr]; prior != nil && (!cfg.SharedReverseAuth || prior.ProxyProtocol != listener.ProxyProtocol) {
			return fmt.Errorf("reverse nodes on the same socket require shared_reverse_auth and matching PROXY protocol")
		}
		binds[addr] = listener
		prefix, err := netip.ParsePrefix(listener.Allow)
		if err != nil || prefix.Bits() == 0 {
			return fmt.Errorf("reverse listener requires a source CIDR allowlist")
		}
	}
	return nil
}
