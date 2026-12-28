package main

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/AlecAivazis/survey/v2"
	"github.com/fatih/color"
	"github.com/hedioum/Hedioum-Pool-Tunnel/config"
	"github.com/hedioum/Hedioum-Pool-Tunnel/internal/sysutil"
)

// --- interactive edit helpers (every prompt pre-fills the current value; Enter keeps it) ---

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

type editPrompts struct{ err error }

func (p *editPrompts) ask(prompt survey.Prompt, value any, opts ...survey.AskOpt) {
	if p.err == nil {
		p.err = survey.AskOne(prompt, value, opts...)
	}
}

func (p *editPrompts) number(msg string, def int, opts ...survey.AskOpt) int {
	if v, err := strconv.Atoi(p.text(msg, strconv.Itoa(def), opts...)); err == nil {
		return v
	}
	return def
}

func (p *editPrompts) text(msg, def string, opts ...survey.AskOpt) string {
	v := def
	p.ask(&survey.Input{Message: msg, Default: def}, &v, opts...)
	return strings.TrimSpace(v)
}

func (p *editPrompts) choice(msg string, opts []string, def string) string {
	v := def
	p.ask(&survey.Select{Message: msg, Options: opts, Default: def}, &v)
	return v
}

func (p *editPrompts) token(current string) (string, bool) {
	change := false
	p.ask(&survey.Confirm{Message: "Change (rotate) the auth token?", Default: false}, &change)
	if !change {
		return current, false
	}
	return sysutil.GenerateSecureToken(), true
}

// editIranNode re-asks each add-node question for an existing node, pre-filled with
// its current values, and updates it in place.
func editIranNode(cfg *config.AppConfig, node config.ForeignNode) bool {
	color.HiBlue("\n--- Edit Node %q (press Enter to keep the current value) ---\n", node.Alias)
	ports := currentNodePorts(node)

	var p editPrompts
	ip := p.text("Foreign Egress IP/host:", nodeTargetIP(node))
	if p.err != nil {
		return false
	}
	types := askMimics(splitCSV(nodeMimicTypesCSV(node)))
	if types == nil {
		return false
	}
	portMap := currentNodePorts(node)
	for _, ty := range types {
		portMap[ty] = p.number(fmt.Sprintf("  %s port:", ty), ports[ty], survey.WithValidator(validatePortInput))
	}
	sni := p.text("TLS SNI (foreign domain; blank = none):", firstEndpointSNI(node))
	socks := p.number("Local SOCKS5 bind port:", node.LocalSocksPort, survey.WithValidator(validatePortInput))
	minC := p.number("Min warm-up connections:", node.MinConnections)
	maxC := p.number("Max connections:", node.MaxConnections)
	bw := p.number("Per-connection Mbps cap:", node.BandwidthLimitMbps)
	jit := p.number("Bandwidth jitter Mbps:", node.BandwidthJitterMbps)
	tok, rotate := p.token(node.AuthToken)
	if p.err != nil {
		return false
	}
	if rotate {
		color.Yellow("[!] New token: %s — update the foreign server to match.", tok)
	}

	cfg.UpdateForeignNode(editedNode(node, socks, tok, buildEndpoints(ip, types, portMap, sni), minC, maxC, bw, jit))
	color.Green("[✓] Node %q updated (target %s, mimics: %s).", node.Alias, ip, strings.Join(types, ","))
	return true
}

// editedNode applies the answers of the interactive edit to a copy of node.
// Settings the wizard does not ask about (SOCKS bind address, TUN, DNS,
// gateway, legacy target fields) are kept as they were.
func editedNode(node config.ForeignNode, socks int, token string, eps []config.Endpoint, minC, maxC, bw, jit int) config.ForeignNode {
	n := node
	n.LocalSocksPort = socks
	n.AuthToken = token
	n.Endpoints = eps
	n.MinConnections = minC
	n.MaxConnections = maxC
	n.BandwidthLimitMbps = bw
	n.BandwidthJitterMbps = jit
	return n
}

// editForeignConfig re-asks each foreign setup question, pre-filled with the current
// values, and updates the config in place. It returns false (and leaves cfg unchanged)
// when the result does not fit the port-sharing settings, so nothing is saved.
func editForeignConfig(cfg *config.AppConfig) bool {
	orig := cloneSharingState(cfg)
	color.HiBlue("\n--- Edit Foreign Configuration (press Enter to keep the current value) ---\n")
	ports := currentForeignPorts(cfg)

	types := askMimics(splitCSV(mimicTypesCSV(cfg.Mimics)))
	if types == nil {
		return false
	}
	var p editPrompts
	portMap := conventionalPorts()
	for _, ty := range types {
		portMap[ty] = p.number(fmt.Sprintf("  %s port:", ty), ports[ty])
	}
	decoyDefault := cfg.DecoyPort
	if decoyDefault == 0 {
		decoyDefault = 2022
	}
	decoyPort := decoyDefault
	if containsStr(types, "ssh") {
		decoyPort = p.number("Decoy sshd port:", decoyDefault)
	}
	sni := p.text("TLS SNI/CN (blank = none):", firstServerName(cfg.Mimics))
	domain := p.text("Domain for a real certificate (blank = self-signed):", cfg.Domain)
	email := cfg.ACMEEmail
	if domain != "" {
		email = p.text("Let's Encrypt account email (optional):", cfg.ACMEEmail)
	}
	styleDef := cfg.DecoyStyle
	if styleDef == "" {
		styleDef = "apache"
	}
	style := p.choice("Decoy persona for unauthorized probes:", []string{"apache", "directadmin"}, styleDef)
	modeDef := cfg.EgressIPMode
	if modeDef == "" {
		modeDef = "ipv4"
	}
	mode := p.choice("Egress IP mode:", []string{"ipv4", "ipv6", "dual"}, modeDef)
	tok, changed := p.token(cfg.AuthToken)
	if p.err != nil {
		return false
	}
	if changed {
		color.Yellow("[!] New token: %s — update every Iran hub node that dials this server.", tok)
	}

	cfg.Mimics = buildForeignMimicList(types, portMap, decoyPort, sni)
	cfg.ForeignListenPort = portMap["ssh"]
	cfg.DecoyPort = decoyPort
	cfg.Domain = domain
	cfg.ACMEEmail = email
	cfg.DecoyStyle = style
	cfg.EgressIPMode = mode
	cfg.AuthToken = tok
	if !checkSharingAfterEdit(cfg) {
		*cfg = *orig
		color.Red("[x] Nothing was saved.")
		return false
	}
	color.Green("[✓] Foreign configuration updated (mimics: %s, domain: %q, style: %s).", strings.Join(types, ","), domain, style)
	return true
}

// checkSharingAfterEdit keeps the port-sharing settings in step with an edited mimic
// set: entries for removed mimics are dropped, and a front proxy that no longer fits
// (for example a new domain that differs from the tunnel SNI) is refused. The ports
// asked above are always the public ports; a front-proxied listener keeps its local port.
func checkSharingAfterEdit(cfg *config.AppConfig) bool {
	for _, n := range pruneSharing(cfg) {
		color.Yellow("[!] %s", n)
	}
	if err := validateSharing(cfg); err != nil {
		color.Red("[x] Port sharing: %v", err)
		return false
	}
	for _, w := range sharingWarnings(cfg) {
		color.Yellow("[!] %s", w)
	}
	if len(cfg.FrontProxy) > 0 {
		color.Cyan("[i] A front proxy is in use: print its config again (Advanced Settings > Front proxy > Show) in case the SNI or ports changed.")
	}
	return true
}

// cloneSharingState copies cfg deeply enough to undo an edit of the foreign settings
// (the mimic list and the port-sharing maps, which pruneSharing changes in place).
func cloneSharingState(cfg *config.AppConfig) *config.AppConfig {
	c := *cfg
	c.Mimics = append([]config.MimicListener(nil), cfg.Mimics...)
	if cfg.FrontProxy != nil {
		c.FrontProxy = map[string]int{}
		for k, v := range cfg.FrontProxy {
			c.FrontProxy[k] = v
		}
	}
	if cfg.SNIPassthrough != nil {
		c.SNIPassthrough = map[string]map[string]string{}
		for ty, routes := range cfg.SNIPassthrough {
			c.SNIPassthrough[ty] = map[string]string{}
			for k, v := range routes {
				c.SNIPassthrough[ty][k] = v
			}
		}
	}
	return &c
}
